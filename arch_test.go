package vernier_test

import (
	"bytes"
	"encoding/json"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	vernier "github.com/yreidev/vernier"
	"github.com/yreidev/vernier/internal/release"
)

const modulePrefix = "github.com/yreidev/vernier/"

func repoRootDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate go.mod from %s", wd)
		}
		dir = parent
	}
}

func countFileLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	lines := bytes.Count(data, []byte("\n"))
	if data[len(data)-1] != '\n' {
		lines++
	}
	return lines
}

// TestPackageLayerBoundaries enforces the internal/ dependency DAG so cyclic imports,
// inverted persistence/notify edges, and direct admin->store/engine couplings fail CI.
func TestPackageLayerBoundaries(t *testing.T) {
	root := repoRootDir(t)
	fset := token.NewFileSet()
	graph := make(map[string]map[string]struct{})

	for _, top := range []string{"cmd", "internal"} {
		topDir := filepath.Join(root, top)
		err := filepath.WalkDir(topDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "dist" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") ||
				strings.HasSuffix(name, "_test.go") ||
				strings.HasSuffix(name, ".gen.go") {
				return nil
			}

			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			pkg := filepath.ToSlash(filepath.Dir(rel))
			if graph[pkg] == nil {
				graph[pkg] = make(map[string]struct{})
			}

			fileAST, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse imports of %s: %v", rel, err)
			}
			for _, imp := range fileAST.Imports {
				raw := strings.Trim(imp.Path.Value, `"`)
				if !strings.HasPrefix(raw, modulePrefix) {
					continue
				}
				target := strings.TrimPrefix(raw, modulePrefix)
				graph[pkg][target] = struct{}{}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", top, err)
		}
	}

	// 1. Acyclic internal/... import graph via 3-color DFS.
	state := make(map[string]int, len(graph)) // 0=unvisited, 1=visiting, 2=done
	var stack []string
	var visit func(pkg string)
	visit = func(pkg string) {
		state[pkg] = 1
		stack = append(stack, pkg)
		deps := make([]string, 0, len(graph[pkg]))
		for dep := range graph[pkg] {
			deps = append(deps, dep)
		}
		sort.Strings(deps)
		for _, dep := range deps {
			switch state[dep] {
			case 1:
				t.Fatalf("cyclic internal package dependency detected: %s -> %s", strings.Join(stack, " -> "), dep)
			case 0:
				visit(dep)
			}
		}
		stack = stack[:len(stack)-1]
		state[pkg] = 2
	}

	allPkgs := make([]string, 0, len(graph))
	for pkg := range graph {
		allPkgs = append(allPkgs, pkg)
	}
	sort.Strings(allPkgs)
	for _, pkg := range allPkgs {
		if state[pkg] == 0 {
			visit(pkg)
		}
	}

	// 2. No internal/* package may import cmd/*.
	for _, pkg := range allPkgs {
		if !strings.HasPrefix(pkg, "internal/") {
			continue
		}
		for dep := range graph[pkg] {
			if strings.HasPrefix(dep, "cmd/") || dep == "cmd" {
				t.Errorf("layer violation: %s must not import %s", pkg, dep)
			}
		}
	}

	// 3. Layer 0 core packages must have zero internal Vernier dependencies.
	layer0 := []string{
		"internal/domain",
		"internal/config",
		"internal/release",
		"internal/webembed",
		"internal/admin/gen",
	}
	for _, pkg := range layer0 {
		for dep := range graph[pkg] {
			t.Errorf("layer-0 violation: %s must not depend on internal package %s", pkg, dep)
		}
	}

	// 4. internal/store may only depend on internal/config and internal/domain.
	allowedStoreDeps := map[string]bool{
		"internal/config": true,
		"internal/domain": true,
	}
	for dep := range graph["internal/store"] {
		if !allowedStoreDeps[dep] {
			t.Errorf("store boundary violation: internal/store must only import config/domain, got %s", dep)
		}
	}

	// 5. Leaf packages may only depend on internal/domain.
	leafPkgs := []string{
		"internal/protocol",
		"internal/health",
		"internal/inflight",
		"internal/ratelimit",
		"internal/routing",
		"internal/session",
		"internal/telemetry",
		"internal/notify",
	}
	for _, pkg := range leafPkgs {
		for dep := range graph[pkg] {
			if dep != "internal/domain" {
				t.Errorf("leaf boundary violation: %s must only import internal/domain, got %s", pkg, dep)
			}
		}
	}

	// 6. internal/admin must interact with persistence/data-plane via interfaces, never concrete packages.
	forbiddenAdminDeps := map[string]bool{
		"internal/store":     true,
		"internal/executor":  true,
		"internal/ingress":   true,
		"internal/scheduler": true,
	}
	for dep := range graph["internal/admin"] {
		if forbiddenAdminDeps[dep] {
			t.Errorf("admin boundary violation: internal/admin must not import %s", dep)
		}
	}
}

// TestHandwrittenFileSizeBudget guards against re-accumulation of monolithic source files.
func TestHandwrittenFileSizeBudget(t *testing.T) {
	const (
		maxGoLines  = 2000
		maxWebLines = 1500
	)
	root := repoRootDir(t)

	for _, relRoot := range []string{"embed_changelog.go", "arch_test.go", "cmd", "internal"} {
		start := filepath.Join(root, relRoot)
		err := filepath.WalkDir(start, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "dist" || d.Name() == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") ||
				strings.HasSuffix(name, "_test.go") ||
				strings.HasSuffix(name, ".gen.go") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			lines := countFileLines(data)
			if lines > maxGoLines {
				rel, _ := filepath.Rel(root, path)
				t.Errorf("handwritten Go file %s exceeds %d lines (%d lines)", filepath.ToSlash(rel), maxGoLines, lines)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk Go files at %s: %v", relRoot, err)
		}
	}

	webSrc := filepath.Join(root, "web", "src")
	err := filepath.WalkDir(webSrc, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "__tests__" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !(strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".tsx")) {
			return nil
		}
		if strings.HasSuffix(name, ".test.ts") || strings.HasSuffix(name, ".test.tsx") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "web/src/api/schema.d.ts" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lines := countFileLines(data)
		if lines > maxWebLines {
			t.Errorf("handwritten Web file %s exceeds %d lines (%d lines)", relSlash, maxWebLines, lines)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk web/src: %v", err)
	}
}

// TestGoFormattingClean ensures all non-generated Go files remain gofmt-clean.
func TestGoFormattingClean(t *testing.T) {
	root := repoRootDir(t)
	for _, relRoot := range []string{"embed_changelog.go", "arch_test.go", "cmd", "internal"} {
		start := filepath.Join(root, relRoot)
		err := filepath.WalkDir(start, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "dist" {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".gen.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			formatted, err := format.Source(src)
			if err != nil {
				rel, _ := filepath.Rel(root, path)
				t.Errorf("gofmt parse error in %s: %v", filepath.ToSlash(rel), err)
				return nil
			}
			if !bytes.Equal(src, formatted) {
				rel, _ := filepath.Rel(root, path)
				t.Errorf("file %s is not gofmt-formatted", filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s for gofmt: %v", relRoot, err)
		}
	}
}

// TestFrontendTestHygiene ensures Vitest env pragmas and CSS.escape polyfills stay centralized.
func TestFrontendTestHygiene(t *testing.T) {
	root := repoRootDir(t)
	testsDir := filepath.Join(root, "web", "src", "__tests__")
	err := filepath.WalkDir(testsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if name == "setup.ts" || !(strings.HasSuffix(name, ".ts") || strings.HasSuffix(name, ".tsx")) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		content := string(data)
		if strings.Contains(content, "@vitest-environment") {
			t.Errorf("%s contains deprecated @vitest-environment pragma (configured globally in web/vite.config.ts)", filepath.ToSlash(rel))
		}
		if strings.Contains(content, "globalThis.CSS") {
			t.Errorf("%s contains inline globalThis.CSS polyfill (centralized in web/src/__tests__/setup.ts)", filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk web/src/__tests__: %v", err)
	}
}

// TestVersionParity verifies SSoT alignment across Go default version, web/package.json, and docs/CHANGELOG.md.
func TestVersionParity(t *testing.T) {
	root := repoRootDir(t)
	expected := strings.TrimSpace(release.DefaultVersion)
	if !release.Valid(expected) {
		t.Fatalf("release.DefaultVersion %q is not valid SemVer 2.0.0", expected)
	}

	rawPkg, err := os.ReadFile(filepath.Join(root, "web", "package.json"))
	if err != nil {
		t.Fatalf("read web/package.json: %v", err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(rawPkg, &pkg); err != nil {
		t.Fatalf("parse web/package.json: %v", err)
	}
	if pkg.Version != expected {
		t.Errorf("version mismatch: web/package.json=%q, release.DefaultVersion=%q", pkg.Version, expected)
	}

	re := regexp.MustCompile(`(?m)^## \[([^\]]+)\]`)
	match := re.FindStringSubmatch(vernier.EmbeddedChangelog)
	if len(match) < 2 {
		t.Fatalf("no ## [version] heading found in embedded docs/CHANGELOG.md")
	}
	if match[1] != expected {
		t.Errorf("version mismatch: docs/CHANGELOG.md top heading=%q, release.DefaultVersion=%q", match[1], expected)
	}
}

// TestHeroUISwitchAnatomy guards against HeroUI v3.1 Switch slot regressions where
// <Switch.Control> sits outside <Switch.Content> or <Description> sits inside <Switch.Content>.
func TestHeroUISwitchAnatomy(t *testing.T) {
	root := repoRootDir(t)
	webSrc := filepath.Join(root, "web", "src")
	switchBlockRe := regexp.MustCompile(`(?s)<Switch(?:\s|>)[\s\S]*?</Switch>`)

	err := filepath.WalkDir(webSrc, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "__tests__" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".tsx") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		relSlash := filepath.ToSlash(rel)

		blocks := switchBlockRe.FindAllStringIndex(string(data), -1)
		for _, span := range blocks {
			block := string(data[span[0]:span[1]])
			line := 1 + bytes.Count(data[:span[0]], []byte("\n"))

			openContentIdx := strings.Index(block, "<Switch.Content")
			closeContentIdx := strings.Index(block, "</Switch.Content>")
			ctrlIdx := strings.Index(block, "<Switch.Control")

			if openContentIdx < 0 || closeContentIdx < 0 {
				t.Errorf("%s:%d <Switch> missing <Switch.Content>...</Switch.Content> wrapper", relSlash, line)
				continue
			}
			if ctrlIdx < openContentIdx || ctrlIdx > closeContentIdx {
				t.Errorf("%s:%d <Switch.Control> must be nested inside <Switch.Content> for HeroUI v3.2+", relSlash, line)
			}
			if strings.Contains(block[openContentIdx:closeContentIdx], "<Description") {
				t.Errorf("%s:%d <Description> must be a sibling outside <Switch.Content>", relSlash, line)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk web/src for Switch anatomy: %v", err)
	}
}

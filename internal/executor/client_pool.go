package executor

import (
	"strings"
	"sync"
	"time"

	"github.com/imroc/req/v3"
)

type clientPoolKey struct {
	upstreamID string
	proxyURL   string
}

// ClientPool caches configured imroc/req/v3 HTTP/2 clients keyed by (upstreamID, proxyURL).
// Each client enables automatic transparent decompression (gzip/br/zstd/deflate),
// HTTP/2 keep-alive connection reuse, optional per-upstream proxy routing, and disables
// automatic full-body buffering so SSE streams flow directly through ContentGate.
type ClientPool struct {
	mu      sync.RWMutex
	clients map[clientPoolKey]*req.Client
}

// NewClientPool creates an empty upstream HTTP client pool.
func NewClientPool() *ClientPool {
	return &ClientPool{
		clients: make(map[clientPoolKey]*req.Client),
	}
}

// Get returns a cached *req.Client for (upstreamID, proxyURL), creating one if needed.
func (p *ClientPool) Get(upstreamID, proxyURL string) *req.Client {
	key := clientPoolKey{
		upstreamID: strings.TrimSpace(upstreamID),
		proxyURL:   strings.TrimSpace(proxyURL),
	}

	p.mu.RLock()
	if c, ok := p.clients[key]; ok {
		p.mu.RUnlock()
		return c
	}
	p.mu.RUnlock()

	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.clients[key]; ok {
		return c
	}

	c := newUpstreamClient(key.proxyURL)
	p.clients[key] = c
	return c
}

// Evict removes all cached clients associated with upstreamID (e.g. after proxy config update).
func (p *ClientPool) Evict(upstreamID string) {
	id := strings.TrimSpace(upstreamID)
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, c := range p.clients {
		if k.upstreamID == id {
			c.GetClient().CloseIdleConnections()
			delete(p.clients, k)
		}
	}
}

// CloseIdleConnections closes idle pooled connections across all cached clients.
func (p *ClientPool) CloseIdleConnections() {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, c := range p.clients {
		c.GetClient().CloseIdleConnections()
	}
}

func newUpstreamClient(proxyURL string) *req.Client {
	c := req.C().
		SetTimeout(0). // Streaming durations are governed by per-request ctx & FirstContentTimeout.
		SetCookieJar(nil).
		EnableKeepAlives().
		EnableCompression().
		DisableAutoReadResponse().
		SetTLSHandshakeTimeout(10 * time.Second)

	c.Transport.IdleConnTimeout = 90 * time.Second
	c.Transport.MaxIdleConns = 128
	c.Transport.MaxIdleConnsPerHost = 32
	c.Transport.ExpectContinueTimeout = 1 * time.Second

	if proxyURL != "" {
		c.SetProxyURL(proxyURL)
	}
	return c
}

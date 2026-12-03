import { useRef, type KeyboardEvent, type ReactNode } from "react";

export interface SegmentedTabItem<T extends string = string> {
  id: T;
  label: ReactNode;
}

export interface SegmentedTabsProps<T extends string = string> {
  ariaLabel: string;
  items: ReadonlyArray<SegmentedTabItem<T>>;
  value: T;
  onChange: (next: T) => void;
  fullWidth?: boolean;
  className?: string;
}

/**
 * Accessible, zero-jank segmented tab bar matching HeroUI v3's segmented capsule aesthetic
 * without React Aria SelectionIndicator's microtask flushSync layout loops.
 */
export function SegmentedTabs<T extends string = string>({
  ariaLabel,
  items,
  value,
  onChange,
  fullWidth = false,
  className = "",
}: SegmentedTabsProps<T>) {
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const handleKeyDown = (e: KeyboardEvent<HTMLButtonElement>, idx: number) => {
    if (items.length === 0) return;
    let nextIdx = -1;
    if (e.key === "ArrowRight") {
      nextIdx = (idx + 1) % items.length;
    } else if (e.key === "ArrowLeft") {
      nextIdx = (idx - 1 + items.length) % items.length;
    } else if (e.key === "Home") {
      nextIdx = 0;
    } else if (e.key === "End") {
      nextIdx = items.length - 1;
    }
    if (nextIdx >= 0) {
      e.preventDefault();
      const target = items[nextIdx];
      if (target) {
        onChange(target.id);
        tabRefs.current[nextIdx]?.focus();
      }
    }
  };

  return (
    <div
      role="tablist"
      aria-label={ariaLabel}
      className={`inline-flex max-w-full flex-wrap items-center gap-1 rounded-2xl bg-default p-1 ${
        fullWidth ? "w-full" : "w-fit"
      } ${className}`}
    >
      {items.map((item, idx) => {
        const selected = item.id === value;
        return (
          <button
            key={item.id}
            ref={(el) => {
              tabRefs.current[idx] = el;
            }}
            type="button"
            role="tab"
            aria-selected={selected}
            tabIndex={selected ? 0 : -1}
            onClick={() => {
              if (!selected) {
                onChange(item.id);
              }
            }}
            onKeyDown={(e) => handleKeyDown(e, idx)}
            className={`inline-flex h-8 items-center justify-center rounded-xl px-3.5 text-sm font-medium whitespace-nowrap transition-colors outline-none select-none focus-visible:ring-2 focus-visible:ring-focus ${
              fullWidth ? "flex-1" : ""
            } ${
              selected
                ? "bg-surface text-foreground shadow-xs"
                : "cursor-pointer text-muted hover:text-foreground"
            }`}
          >
            {item.label}
          </button>
        );
      })}
    </div>
  );
}

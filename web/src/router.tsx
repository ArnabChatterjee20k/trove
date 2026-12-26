import { type MouseEvent, type ReactNode, useSyncExternalStore } from "react";

const moved = "trove:moved";

function subscribe(onChange: () => void) {
  window.addEventListener("popstate", onChange);
  window.addEventListener(moved, onChange);
  return () => {
    window.removeEventListener("popstate", onChange);
    window.removeEventListener(moved, onChange);
  };
}

export function usePath(): string {
  return useSyncExternalStore(subscribe, () => location.pathname);
}

/** A link inside the app. New tabs and middle clicks work as usual. */
export function Link({ to, children }: { to: string; children: ReactNode }) {
  const current = usePath() === to;

  function open(event: MouseEvent) {
    if (event.button || event.metaKey || event.ctrlKey || event.shiftKey)
      return;
    event.preventDefault();
    history.pushState(null, "", to);
    window.dispatchEvent(new Event(moved));
  }

  return (
    <a href={to} onClick={open} aria-current={current ? "page" : undefined}>
      {children}
    </a>
  );
}

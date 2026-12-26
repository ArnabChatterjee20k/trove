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

/** The part of the address after "?". */
export function useQuery(): URLSearchParams {
  return new URLSearchParams(
    useSyncExternalStore(subscribe, () => location.search),
  );
}

export function goTo(path: string) {
  history.pushState(null, "", path);
  window.dispatchEvent(new Event(moved));
}

/** A link inside the app. New tabs and middle clicks work as usual. */
export function Link({ to, children }: { to: string; children: ReactNode }) {
  const current = usePath() === to;

  function open(event: MouseEvent) {
    if (event.button || event.metaKey || event.ctrlKey || event.shiftKey)
      return;
    event.preventDefault();
    goTo(to);
  }

  return (
    <a href={to} onClick={open} aria-current={current ? "page" : undefined}>
      {children}
    </a>
  );
}

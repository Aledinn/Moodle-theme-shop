import { useEffect, useState } from "react";

type ThemeMode = "system" | "light" | "dark";
const storageKey = "shop-appearance";

function storedMode(): ThemeMode {
  try {
    const value = localStorage.getItem(storageKey);
    return value === "dark" || value === "light" ? value : "system";
  } catch {
    return "system";
  }
}

function applyMode(mode: ThemeMode) {
  const root = document.documentElement;
  if (mode === "system") delete root.dataset.appearance;
  else root.dataset.appearance = mode;
  const dark = mode === "dark" || (mode === "system" && window.matchMedia?.("(prefers-color-scheme: dark)").matches);
  document.querySelector('meta[name="theme-color"]')?.setAttribute("content", dark ? "#191b20" : "#f8f2e8");
}

export function ThemePreference() {
  const [mode, setMode] = useState(storedMode);
  useEffect(() => {
    applyMode(mode);
    const media = window.matchMedia?.("(prefers-color-scheme: dark)");
    const syncSystem = () => applyMode(mode);
    const syncStorage = (event: StorageEvent) => {
      if (event.key === storageKey || event.key === null) setMode(storedMode());
    };
    media?.addEventListener("change", syncSystem);
    window.addEventListener("storage", syncStorage);
    return () => {
      media?.removeEventListener("change", syncSystem);
      window.removeEventListener("storage", syncStorage);
    };
  }, [mode]);

  return <label className="theme-preference">
    <span>Appearance</span>
    <select value={mode} onChange={(event) => {
      const value = event.target.value as ThemeMode;
      try {
        if (value === "system") localStorage.removeItem(storageKey);
        else localStorage.setItem(storageKey, value);
      } catch {
        // The current page can use the selection when storage is unavailable.
      }
      applyMode(value);
      setMode(value);
    }}>
      <option value="system">System</option>
      <option value="light">Light</option>
      <option value="dark">Dark</option>
    </select>
  </label>;
}

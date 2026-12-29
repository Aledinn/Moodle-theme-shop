(() => {
  let saved;
  try {
    saved = localStorage.getItem("shop-appearance");
  } catch {
    // When storage is unavailable the stylesheet follows the OS.
  }
  if (saved === "light" || saved === "dark") document.documentElement.dataset.appearance = saved;
  const dark = saved === "dark" || (saved !== "light" && matchMedia("(prefers-color-scheme: dark)").matches);
  document.querySelector('meta[name="theme-color"]').content = dark ? "#191b20" : "#f8f2e8";
})();

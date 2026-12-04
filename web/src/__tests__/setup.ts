if (typeof globalThis.CSS === "undefined") {
  // @ts-expect-error polyfill for JSDOM
  globalThis.CSS = {};
}
if (typeof globalThis.CSS.escape !== "function") {
  globalThis.CSS.escape = (val: string) =>
    String(val).replace(/[^a-zA-Z0-9_-]/g, "\\$&");
}

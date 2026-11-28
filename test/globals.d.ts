// Test-only typing. Node's fetch types `Response.json()` as Promise<unknown>; tests read API responses as dynamic
// JSON (like the browser's DOM types do), so this overload, merged in first, makes it Promise<any> in tests only.
interface Response {
  json(): Promise<any>;
}

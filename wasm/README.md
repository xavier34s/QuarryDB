# quarrydb wasm

Minimal wasm build of quarrydb with auto-detected browser VFS backends
(OPFS → IndexedDB → in-memory). No JS API is exported here; this is a
smoke-test binary. Downstream SDKs import this module and expose their
own JS bridge.

## Build

```
make build
```

Produces `dist/quarrydb.wasm`, `dist/wasm_exec.js`, `dist/loader.js`
and a gzipped `dist/quarrydb.wasm.gz`.

## Manual smoke test in a browser

1. `make build`
2. Create `dist/index.html` (not committed):

   ```html
   <!doctype html>
   <html><head><meta charset=utf-8></head><body>
   <script src="wasm_exec.js"></script>

//go:build js && wasm

package topology

// The browser demo (cmd/sanset-wasm) has no pure-Go SQLite: it uses SQLite's
// WebAssembly build through internal/sqlitejs, under the same driver name.
import _ "github.com/peleg2312/sanset/internal/sqlitejs"

// readDSN in the browser: the file lives in memory already, so no mmap or
// extra page cache (internal/sqlitejs runs only the _pragma entries).
const readDSN = "?mode=ro&_pragma=query_only(1)"

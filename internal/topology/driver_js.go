//go:build js && wasm

package topology

// The browser demo (cmd/sanset-wasm) has no pure-Go SQLite: it uses SQLite's
// WebAssembly build through internal/sqlitejs, under the same driver name.
import _ "github.com/peleg2312/sanset/internal/sqlitejs"

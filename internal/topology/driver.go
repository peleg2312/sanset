//go:build !js

package topology

import _ "modernc.org/sqlite" // pure Go driver "sqlite"

// readDSN opens a snapshot as immutable: SQLite then takes no file locks and
// never checks for changes by other writers. That is safe because a snapshot
// file is never written after it is built: Build writes a temp file and
// renames it over the old path (a new inode; open handles keep the old one),
// and API replicas download each snapshot to a new topology-<sha>.db that
// nothing rewrites. Never copy a new snapshot over a file a server has open.
// The pages are memory-mapped (up to 256 MB, the file is ~100 MB at full
// scale), each connection keeps a 32 MB page cache, and sorts stay in memory.
const readDSN = "?mode=ro&immutable=1&_pragma=query_only(1)&_pragma=mmap_size(268435456)" +
	"&_pragma=cache_size(-32000)&_pragma=temp_store(2)"

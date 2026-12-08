// The JavaScript side of internal/sqlitejs: SQLite's WebAssembly build behind a
// few flat calls that Go can make cheaply. Errors come back as {e: message}.
export function installSQL(sqlite3) {
  const capi = sqlite3.capi;
  const dbs = new Map();
  const stmts = new Map();
  let next = 1;
  const safe = (fn) => (...a) => {
    try {
      const v = fn(...a);
      return v === undefined ? null : v;
    } catch (err) {
      return { e: String(err && err.message ? err.message : err) };
    }
  };
  globalThis.sansetSQL = {
    open: safe((path) => {
      const id = next++;
      dbs.set(id, new sqlite3.oo1.DB(path, "c"));
      return id;
    }),
    close: safe((id) => {
      dbs.get(id)?.close();
      dbs.delete(id);
    }),
    exec: safe((id, sql) => {
      dbs.get(id).exec(sql);
    }),
    changes: safe((id) => {
      const db = dbs.get(id);
      return [db.changes(), Number(capi.sqlite3_last_insert_rowid(db.pointer))];
    }),
    prepare: safe((id, sql) => {
      const sid = next++;
      const st = dbs.get(id).prepare(sql);
      st._db = dbs.get(id);
      stmts.set(sid, st);
      return sid;
    }),
    finalize: safe((sid) => {
      stmts.get(sid)?.finalize();
      stmts.delete(sid);
    }),
    bind: safe((sid, args) => {
      const st = stmts.get(sid);
      st.reset(true);
      if (args.length) st.bind(args);
    }),
    run: safe((sid, args) => {
      const st = stmts.get(sid);
      st.reset(true);
      if (args.length) st.bind(args);
      while (st.step()) {
        /* drain */
      }
      st.reset();
      return [st._db.changes(), Number(capi.sqlite3_last_insert_rowid(st._db.pointer))];
    }),
    columns: safe((sid) => stmts.get(sid).getColumnNames()),
    reset: safe((sid) => {
      stmts.get(sid)?.reset();
    }),
    // Up to max rows in one crossing (the Go driver reads rows this way: a
    // crossing per cell cost seconds on the estate-wide scans). Per cell two
    // numbers in nums: [type, value], where type is 1 int, 2 float, 3 text,
    // 4 blob, 5 null, and value is the number, or for text and blob the
    // length of its bytes, which follow one another in bytes. An int beyond
    // 2^53 travels as text with type 6. n < max: the statement is done.
    steps: safe((sid, max) => {
      const st = stmts.get(sid);
      const x = sqlite3.wasm.exports;
      const p = st.pointer;
      const cols = x.sqlite3_column_count(p);
      let nums = new Float64Array(Math.max(2 * cols * max, 2));
      let bytes = new Uint8Array(1 << 16);
      let nb = 0;
      let k = 0;
      const put = (src) => {
        if (nb + src.length > bytes.length) {
          const b = new Uint8Array(Math.max(2 * bytes.length, nb + src.length));
          b.set(bytes.subarray(0, nb));
          bytes = b;
        }
        bytes.set(src, nb);
        nb += src.length;
      };
      const enc = new TextEncoder();
      let n = 0;
      for (; n < max; n++) {
        const rc = x.sqlite3_step(p);
        if (rc === 101) break; // SQLITE_DONE
        if (rc !== 100) throw new Error(capi.sqlite3_errmsg(st._db.pointer) || `step: code ${rc}`);
        for (let i = 0; i < cols; i++) {
          let t = x.sqlite3_column_type(p, i);
          let v = 0;
          if (t === 1 || t === 2) {
            v = x.sqlite3_column_double(p, i);
            if (t === 1 && !(Math.abs(v) <= Number.MAX_SAFE_INTEGER)) {
              const s = enc.encode(String(capi.sqlite3_column_int64(p, i)));
              put(s);
              t = 6;
              v = s.length;
            }
          } else if (t === 3 || t === 4) {
            const ptr = t === 3 ? x.sqlite3_column_text(p, i) : x.sqlite3_column_blob(p, i);
            v = x.sqlite3_column_bytes(p, i);
            if (v) put(sqlite3.wasm.heap8u().subarray(ptr, ptr + v));
          }
          nums[k++] = t;
          nums[k++] = v;
        }
      }
      return [n, new Uint8Array(nums.buffer, 0, k * 8), bytes.subarray(0, nb)];
    }),
  };
}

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
    // One row as [type, value, ...]: 1 int, 6 int as text, 2 float, 3 text, 4 blob, 5 null.
    step: safe((sid) => {
      const st = stmts.get(sid);
      if (!st.step()) return null;
      const n = st.columnCount;
      const out = new Array(2 * n);
      for (let i = 0; i < n; i++) {
        const t = capi.sqlite3_column_type(st.pointer, i);
        let v = null;
        let k = t;
        if (t === 1) {
          v = st.get(i);
          if (typeof v === "bigint") {
            if (v <= Number.MAX_SAFE_INTEGER && v >= -Number.MAX_SAFE_INTEGER) v = Number(v);
            else {
              v = v.toString();
              k = 6;
            }
          }
        } else if (t === 2 || t === 3 || t === 4) v = st.get(i);
        out[2 * i] = k;
        out[2 * i + 1] = v;
      }
      return out;
    }),
  };
}

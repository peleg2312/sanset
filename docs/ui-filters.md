# Cascading list filters

Each filter's options count under the OTHER active filters (Gilad: "each filter is affected by the
other filters in the options it shows you"). Options with nothing left are hidden; the chosen value
stays visible at 0.

**Server-side lists** (vCenter, array, cluster): `useVcOpts(f)`, `useArrayOpts(f)` and
`useClusterOpts(f)` in `components/ListFilters.tsx` read `GET /api/facets?vc=&array=&cluster=`
(site via the site picker). Each list ignores its own key: vCenters under array+cluster, arrays
under vc+cluster, clusters under vc+array. `ListFilters` does it for you with `arrays` / `vcs` set
to `true`. The vc x cluster x array table is built once per topology snapshot
(`internal/topology/facets.go`); every filter mix after that is answered from memory.

**Client-side lists** (rows already loaded), how to adopt `facetOpts` (`components/listFilter.ts`):

1. Write the page's filters once as row tests, falsy while unset:
   `const filters: RowFilters<Row> = { fabric: f.fabric && ((r) => r.Fabric === f.fabric), sw: f.sw && ((r) => r.Switch === f.sw), q: f.q && ((r) => matchText(f.q, r.Name)) };`
2. Filter the rows with all of them: `rows.filter((r) => Object.values(filters).every((t) => !t || t(r)))`.
3. Build each dropdown from the same object, naming its own key:
   `facetOpts(rows, filters, "sw", (r) => r.Switch, { all: "All", selected: f.sw })`.
4. Options: `label` (value to text), `byName` (name order instead of most rows first), `all` (a leading "" option with the total).
5. Replace `optsFrom(rows, ...)` with it; Chips take the same options (`{ label: (k) => \`Fabric ${k}\`, selected: f.fabric, byName: true }`).

Used by: VmList, LunList, FabricPage (problem ports), CongestionPage, OpticsPage, SwitchHealthPage, ArrayList.

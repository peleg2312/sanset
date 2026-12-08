# Automatic app discovery (research and prototype, not wired)

Gilad removed the hand-made Apps list (PR 98): too many apps to type in, many with one VM. This note asks
whether SANset can find apps by itself, with no agent in the VMs and nothing typed in. The prototype is
`internal/appdisco`. The API and UI do not use it.

## What other tools do
| Tool | How it finds apps | What it needs |
|---|---|---|
| NetApp DII | You create apps **by hand** and assign them through queries or annotation rules. Volumes inherit the host's app. VMware tags can be mapped to annotations. Nothing is found automatically. | People ([applications](https://docs.netapp.com/us-en/cloudinsights/pdfs/sidebar/Working_with_Applications.pdf), [annotation rules](https://docs.netapp.com/us-en/data-infrastructure-insights/task_create_annotation_rules.html), [VMware tags KB](https://kb.netapp.com/Cloud/ncds/nds/dii/dii_kbs/How_to_map_VMware_tags_to_Data_Infrastructure_Insights_annotations)) |
| Aria Operations | Application objects come from Service Discovery (running services and the links between VMs) or the Application Management Pack. | VMware Tools inside the guest, plus vCenter guest-operations rights or credential-less "service configuration" rights ([apps](https://docs.vmware.com/en/VMware-Aria-Operations/8.18/Configuring-Operations/GUID-6022CA0C-D28C-43F2-9AB6-04F6B7C07D70.html), [privileges](https://docs.vmware.com/en/VMware-Aria-Operations/8.18/Configuring-Operations/GUID-3BFFC92A-9902-4CF2-945E-EA453733B426.html), [credential-less KB](https://knowledge.broadcom.com/external/article/315992/)) |
| Aria Ops for Networks (vRNI) | Four ways: vSphere/NSX **tags**, a **name regex** (`App:Tier:VM`), **flows** (traffic analysis that needs 10+ VMs, 100+ flows, an Enterprise license), or a CSV from a CMDB. It notes that "VMs with random names can't be grouped this way". | NetFlow/IPFIX from vSphere ([discovery](https://docs.vmware.com/en/VMware-Aria-Operations-for-Networks/6.13/Using-Operations-for-Networks/GUID-71D10285-1CA6-4F85-A5D8-01B0BEEF3BC2.html)) |
| ServiceNow Service Mapping | Patterns (logs in to the hosts), tags, traffic, or ML suggestions that need training and repeated discovery runs. | MID server credentials ([methods](https://www.servicenow.com/docs/r/it-operations-management/service-mapping/choose-mapping-method.html)) |
| Turbonomic | Gets business apps from an APM (AppDynamics, Dynatrace and similar), not from vCenter. | An APM ([AWS guide](https://docs.aws.amazon.com/prescriptive-guidance/latest/migration-tools/discovery-turbonomic.html)) |
| Virtana | Agentless or login-based (SSH/WMI), plus NetFlow for dependencies. | Logins to the hosts ([AWS guide](https://docs.aws.amazon.com/prescriptive-guidance/latest/migration-tools/discovery-virtana.html)) |
| Dell CloudIQ / APEX AIOps | Maps VMs to datastores and volumes. I found no app grouping. | — |
| Datadog, Dynatrace | An agent in every VM. | Not possible here. |
| Kubernetes / OpenShift | The namespace, plus the recommended labels `app.kubernetes.io/part-of` and `/name` ([labels](https://kubernetes.io/docs/concepts/overview/working-with-objects/common-labels)). | Already authoritative. |

**Conclusion:** no product finds apps reliably on its own. Every one relies on one of these:
(a) metadata that people already keep (tags, CMDB, labels),
(b) a naming convention, which you give it as a regex,
(c) traffic or in-guest access.
SANset cannot use (c): it is read-only, has no NetFlow, and puts nothing inside the VMs.

## What SANset has or could get cheaply
- **kuparashit**: VM → host → compute cluster, home datastore (data disks on one vCenter), RDM NAAs, and the
  datastore cluster. It has **no folder, tags or resource pool**.
- **Aria**: we call only `/api/resources` and `stats/query`. Tags and folder could come from one hourly call,
  `POST /suite-api/api/resources/properties/latest/query` with `resourceIds` and `propertyKeys`, chunked
  ([API](https://developer.broadcom.com/xapis/vmware-vrealize-operations-api/8.10.0/api/resources/properties/latest/query/post)).
  Assumed keys: `summary|tag` (vSphere tags as `[<Category-Tag>, ...]`) and `summary|parentFolder`. Aria custom groups
  and Application objects could be read with `/api/resources?resourceKind=...`, if the site has any.
- **OpenShift**: the namespace is already on every PV (`claim = ns/name`). Labels are not collected. Namespace
  labels would cost one more list call per cluster.
- **PowerMax**: storage group names, cascaded parent/child groups, and RDM groups. The capacity owner rule
  already turns SG names into owners (`SG_ORA_PROD_RDM` → `ORA_PROD`, docs/capacity.md).
- **ONTAP**: SVM and volume names (Harvest). For Trident volumes these are namespace-derived.

## Prototype (`internal/appdisco`)
Signals, strongest first. A group of one VM is never an app; it goes to "other".
1. **vSphere tag** in a category named application/app/service/system → confidence 1.0.
2. **Shared disks**: VMs that share an RDM (RAC nodes, SQL FCI) → 0.9. VMs whose RDMs sit alone in one storage
   group that holds no datastore → 0.8. Groups larger than 2% of the estate count as infrastructure, not an app.
3. **Name**: lower-case the name, split it on `- _ .`, drop digits, and drop words for environment or kind
   (prd, dev, db, web, srv, app…). Words that begin many different names (site or team codes such as
   `tlv-sap`, `tlv-crm`…) are dropped automatically. First the first two words are tried (`ora-rac`), then the
   first word. A name group counts only if its VMs **dominate** the storage groups or compute clusters they sit on:
   80% or more → high (0.85), 50% or more → medium, otherwise low (not shown). A shared-disk group joins the name
   most of its members carry.

Measured (`go test -run TestDiscover -v ./internal/appdisco`, full scale):

| Estate | VMs | High | Medium | Low (hidden) | Other | Precision of shown apps |
|---|---|---|---|---|---|---|
| Demo estate | 36,181 | 69% (13 apps) | 0 | 0.1% | 31% (`app-0420`-style names) | 1.00 |
| Demo with random names | 36,181 | 19% (shared disks only) | 0 | 65% | 15% | 1.00 |
| sansim (`vm00001`, `db00001`) | 36,180 | 4% (shared PowerFlex/NetApp RDMs) | 0 | 0 | 96% | n/a |

**Be honest about these numbers.** The demo builds one app per cluster, per storage group and per name prefix,
so 100% is expected and proves nothing about the site. What the runs do show:
- Random names give **no** high-confidence name apps. Chance name matches stay "low" and are hidden.
- The shared-disk signal holds up without names.
- Names like sansim's give nothing.
Site prefixes are covered by a unit test.

## Failure modes
- **No naming convention** (or names by OS/role only, such as `srv1234`): names give nothing. Only shared-disk
  clusters are found, which on the demo is about 20% of VMs.
- **The first word is a technology or tier, not an app** (`ora-…`, `sql-…`): the result is "Oracle", not
  "Payroll". This is still useful for storage, but it is not what an app owner means.
- **One app spread over shared clusters and datastores** (most general-purpose VMs): no storage confirmation,
  so it stays low or hidden.
- **Infrastructure RDM groups** (one SG with RDMs for everything): capped by the 2% rule, but the right cap
  depends on the site.
- **Hebrew or mixed-language names**: the tokenizer handles them, but the noise-word list is English.

## Recommendation
There is a reliable fully automatic way **only if the site already keeps app metadata**: vSphere tags (through
Aria), OpenShift namespaces and labels, or a strict naming convention. Shared-disk clusters are reliable but
cover only the RDM-heavy database VMs. Name clustering confirmed by storage is safe, because it hides what it
cannot confirm. Its coverage depends entirely on Gilad's naming and can only be measured on site.
Suggested rule: ship Apps only if, on site, high-confidence apps cover at least 60% of VMs and a sample of 20 apps
checked by Gilad is right. Otherwise show nothing.

## Questions for Gilad
1. Do you tag VMs in vCenter with an application (a tag category like "Application" or "System")? Does Aria
   show those tags on a VM?
2. Does Aria have Applications, custom groups or Service Discovery turned on?
3. Is there a VM naming convention? Send 30 real VM names from different teams.
4. Do storage group names carry the app (`SG_<APP>_...`)? Send 20 real SG names.
5. OpenShift: do namespaces map to apps, and do you use `app.kubernetes.io/part-of`?
6. Could you run `APPDISCO_KUPDIR=<export folder> go test -run TestSiteExports -v ./internal/appdisco` on a
   machine with Go and the kuparashit exports? It works offline and prints coverage and the top 60 groups. It
   has names, clusters and RDMs only, no storage groups.

## Assumptions to check on site
- The Aria property keys `summary|tag` (and its value format) and `summary|parentFolder`.
- Whether `properties/latest/query` accepts 1,000 IDs per call on Aria 8.x.
- Whether Service Discovery objects exist (resource kind names) if it is turned on.

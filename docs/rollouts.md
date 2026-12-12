# Rollouts (bad-change detector)

Is the new ESXi build, HBA driver, NX-OS release or array code bringing more
faults than the old one? Stop or continue. The method is Microsoft's Gandalf
(NSDI 2020, "Gandalf: An Intelligent, End-To-End Analytics Service for Safe
Deployment in Cloud-Scale Infrastructure"), cut down to what SANset already
collects: no extra calls to any source except one small array read every 6 hours.

## Versions and the "version" change

Each topology build records a version per object (table `versions`):

| Component | Object | From |
| --- | --- | --- |
| NX-OS | switch | `show version` (already read hourly by the MDS collector) |
| PowerMaxOS | array | `ucode` of `GET /sloprovisioning/symmetrix/{id}`, one call per array every 6 hours |
| PowerFlex | system | `systemVersionName` (already read) |
| UCS Manager | UCS domain | the version UCS reports (already read) |
| ESXi | host | `build` in the kuparashit export, when it has one |
| HBA driver | host | `hba_driver` in the kuparashit export, when it has one |

A version that differs from the previous build is a `version` change in What
changed ("mds-a-01: NX-OS 9.3(9) → 9.4(2)"). An object whose version was not
read in one of the two builds is not compared. The change carries a ref
`rollout:<component>|<from>|<to>`, which groups it into a rollout.

## The verdict

A rollout is every change of one component from one version to another. For
each fault kind, SANset counts:

- **votes**: faults on objects after they got the new version;
- **vetoes**: faults on objects still on the old version in the same days
  (from the first change on), and on upgraded objects before their own change,
  over at least as many hours as they have run the new version. A fault that
  shows on both sides is not the version's.

Faults in the hour after each change (the reboot, the logouts of the change
itself) and the 30 minutes before it are not counted. One object counts at
most 4 faults a day on each side, so one port flapping all fortnight stays one
noisy object. When nothing is left on the old version, the days before the
rollout (as many as it ran, 1 to 7) are the comparison.

Under "the version changes nothing" the faults split by exposure (object-hours),
so votes are binomial with p = new hours / all hours. Expected = new hours ×
old rate; ratio = votes / expected.

| Verdict | Rule |
| --- | --- |
| stop | ratio ≥ 2, votes ≥ 5, p < 0.01, at least 3 objects upgraded and 6 hours since the first change, 24 object-hours on each side |
| watch | ratio ≥ 1.5, votes ≥ 3, p < 0.05 (or a stop-sized signal before the guard allows it); or too early to tell |
| looks fine | otherwise |

The rollout takes its worst fault kind; its reason says why (the verdict is a
separate field): "hosts on ESXi 8.0U3c have ×2.7 path flaps (12 vs 4.4 expected)".

## Fault kinds

| Kind | Source | Counted on |
| --- | --- | --- |
| path flaps | `changes(sanset_mds_port_up[1h])` per port (a flap is down and up), HBA logouts and ports going down in What changed | the switch, and the host, array or UCS domain logged in on that port |
| port errors | hours with CRC errors (`sanset_mds_port_crc_errors_total`) | as above |
| slow drain | hours with credit loss (`sanset_mds_port_credit_loss_total`) | as above |
| off-normal latency | VM hours with write latency over 20 ms | the VM's host |
| new setup findings | health check findings and problems that appeared | the objects they name |
| PowerFlex rebuilds | hours with rebuild traffic | the PowerFlex system |
| ONTAP EMS errors | not collected (SANset reads no EMS log) | – |

The metric kinds need the metrics database; without it only path flaps from
What changed and the findings are counted, and the page says so. Each metric
query is one range query over 14 days at 1-hour steps that returns only the
hours with a fault.

## Where it shows

- **Rollouts** page (`/rollouts`, menu Change and maintenance): one card per
  rollout with progress, the reason, the votes/vetoes table, the objects on
  each side, and a three-line stop/continue note.
- **Home**: a "Stop a rollout?" card, only when a rollout is "stop".
- **What changed**: the `version` kind.
- **API**: `GET /api/rollouts` (`?id=component|from|to` for one), cached per
  snapshot for 5 minutes. `POST /api/rollouts/note {"ID": ...}`: the note.
- **MCP / Ask SANset**: tool `rollouts` (`component`, `verdict`).

The note is SANset's own template. With a model configured (`api.ai`) the model
words it from the same numbers; the answer is kept only when it still has the
verdict, the new version and the main fault count, else the template is used.

## Demo and simulator

Demo estate: NX-OS 9.3(9) → 9.4(2) on 6 of the 8 switches on 9.3(9), two a day (looks fine;
mds-*-05/06 stay on 8.4(2c), the Advisories end-of-support row: one version per switch on every page),
and ESXi 8.0U3b → 8.0U3c on cluster WEB-PROD in three waves, whose HBA links
then flap about three times as often (stop).

sansim: `-fault rollout` makes every other switch report NX-OS 9.4(2) and the
first host cluster report ESXi 8.0.3-24280767, with its HBAs down one poll in
12. Run sansim without it until the collector built a snapshot, then restart
it with the fault.

## Assumptions to check on site

- kuparashit esx records: field names `build` and `hba_driver` are guesses.
  Without them ESXi and driver rollouts do not show (switch, array, PowerFlex
  and UCS rollouts still do).
- Unisphere `ucode` on `/sloprovisioning/symmetrix/{id}` (sansim and the probe
  read it there; the probe's `arrays (model, ucode)` check shows it).
- UCS: the version is per domain as UCS Central/Manager reports it, not per FI
  or blade firmware (SANset reads no firmware inventory from UCS).
- ONTAP: no per-cluster version yet (Harvest's `cluster_new_status` or
  `node_labels` may carry one; not read), and no EMS events.
- The thresholds (2x, p < 0.01, 5 faults, 3 objects, 6 hours, 4 faults a day per
  object, 20 ms latency) are first guesses: tune after the first real rollout.
- The topology schema is not bumped (20): a snapshot without the `versions` table (older
  collector) shows no versions and no rollouts until the collector is upgraded.

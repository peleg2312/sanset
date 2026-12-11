Synthetic fixtures. Paths and response keys follow Dell's PyU4V client
(enhanced API v1: systems/{id}/{object}?select=..., performance-categories/{cat}
answering {"id", "metric_instances": [{"id", "metrics": [...]}]}).
The exact list key of /volumes and /storage-groups is not documented publicly,
so the parser accepts a bare array or any single list field.
Replace with sanitized recordings from a real Unisphere 10.1+ once probed.

replication/: classic replication API answers (rdf_group, storagegroup,
storagegroup/{sg}/rdf_group/{n}) and the RDFA performance category, with the
keys PyU4V's replication module and its test data use. Assumed until probed.

u105/: Unisphere / PowerMaxOS 10.5 bulk performance answers and FPIN
notifications (docs/powermax-105.md). Dell did not publish the path or the
answer shape where SANset could read it: written from the press release and
the per-category answer shape. Assumed until `sanset probe` reads a real 10.5.

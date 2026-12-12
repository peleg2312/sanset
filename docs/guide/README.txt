SANset guide
============
index.html            The guide: what SANset does, then step-by-step how-tos. Opens in any browser, no network.
                      The same guide is inside SANset: Guide in the menu, or the ? button at the top right.
sanset-overview.pptx  The slide deck: why SANset, what it does, how to use it, rollout plan.
shots/                Screenshots from the full-scale demo estate (36,180 VMs) on main c96ab7e, not production.
fonts/                Inter and Sora (SIL Open Font License), so the guide needs no web fonts.

Rebuild (developers): docs/guide/build/build.sh in the SANset repo. The text lives in
web/src/guide/content.ts; build/standalone.cjs turns it into index.html.

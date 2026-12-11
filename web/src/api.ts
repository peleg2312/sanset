// The API client and the types that mirror the Go JSON, split by area in
// web/src/data/ so parallel work on different pages does not touch one file
// (docs/dev-areas.md). Pages import from here; add new types to their area's file.
export * from "./data/client";
export * from "./data/inventory";
export * from "./data/perf";
export * from "./data/fabric";
export * from "./data/capacity";
export * from "./data/health";
export * from "./data/changes";
export * from "./data/sources";
export * from "./data/ai";
export * from "./data/report";
export * from "./data/fpin";
export * from "./data/arrays";
export * from "./data/sites";
export * from "./data/timemachine";
export * from "./data/gameday";
export * from "./data/objects";
export * from "./data/views";
export * from "./data/counts";
export * from "./data/arraylife";

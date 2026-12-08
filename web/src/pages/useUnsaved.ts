import { useEffect } from "react";
import { markDirty } from "./unsaved";

/** A Settings tab tells the leave guard whether it holds unsaved edits. */
export function useUnsaved(id: string, dirty: boolean) {
  useEffect(() => { markDirty(id, dirty); }, [id, dirty]);
  useEffect(() => () => markDirty(id, false), [id]);
}

// Null lists from the server (Go writes a nil slice as null).
/**
 * The answer with these list fields as empty lists where the server sent null or left them out. Go writes a
 * nil slice as null, and a page that reads `.length` or `.map` on it would fall over for a site where that
 * list is empty (nothing read yet, nothing matched). Use it in the queryFn of a page that loops over a list.
 */
export function lists<T extends object>(d: T, ...keys: (keyof T)[]): T {
  const out = { ...d };
  for (const k of keys) if ((out[k] as unknown) == null) (out as Record<keyof T, unknown>)[k] = [];
  return out;
}

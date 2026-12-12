// FIDrainLine: on the FI page, which vHBA behind the FI's port-channel on the
// MDS SAN Analytics points at as the slow drainer (the port-load answer, shared cache).
import { useQuery } from "@tanstack/react-query";
import { api, qs } from "../api";
import { DrainBlock, type PortLoadResp } from "./PortLoad";

export function FIDrainLine({ sw, port }: { sw: string; port: string }) {
  const q = useQuery({
    queryKey: ["port-load", sw, port],
    queryFn: ({ signal }) => api<PortLoadResp>(`/api/fabric/port-load${qs({ switch: sw, port })}`, signal),
    staleTime: 60_000,
  });
  if (!q.data?.Drain) return null;
  return <div className="pl">{<DrainBlock d={q.data.Drain} />}</div>;
}

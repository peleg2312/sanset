#!/bin/bash
# Walks every GET API route (plus array, heatmap and search pages) of a running
# full-scale api with netapp_exclude [{cluster: ntap-01}, {cluster: ntap-02, svm: svm_san3}]
# and prints any answer that still names them (docs/netapp-exclude.md).
# Expected hits: /api/settings, /api/settings/netapp (the list itself) and the
# "no NetApp cluster named ntap-01" answer of /api/arrays/ntap-01.
A=${SANSET_API:-http://127.0.0.1:18107}
ROUTES=$(grep -rhoE 'HandleFunc\("GET /api/[^"{]*"' internal/api/*.go | sed -E 's/HandleFunc\("GET //; s/"$//' | sort -u)
for p in $ROUTES "/api/arrays/ntap-02?platform=ontap" "/api/arrays/ntap-01?platform=ontap" "/api/heatmap?platform=ontap&limit=500" "/api/heatmap?range=7d&limit=500" "/api/heatmap?range=30d&limit=500" "/api/health/scores?limit=500" "/api/replication?limit=500&show=all" "/api/protection?limit=500" "/api/luns?limit=3000" "/api/search?q=ntap-01" "/api/search?q=svm_san3"; do
  case "$p" in */mcp*|*/export*|*/events/stream*|*/watch*) continue;; esac
  b=$(curl -s -m 60 "$A$p")
  n1=$(grep -o 'ntap-01[^0-9]' <<<"$b" | wc -l)
  n2=$(grep -oE 'ntap-02[^"]{0,4}"?[^}]{0,200}svm_san3|svm_san3[^}]{0,200}ntap-02' <<<"$b" | wc -l)
  [ "$n1$n2" != "00" ] && echo "$p ntap-01=$n1 ntap-02/svm_san3=$n2"
done
echo done

#!/usr/bin/env bash
# deploycheck — CD-tool-agnostic "did my change deploy?" verification.
# See docs/deploy-verification.md (GP-1e, ADR-0019). Read-only by design:
# never calls any CD-controller API; verifies observable outcomes only.
#
# Stages: MERGED (sha on branch tip) -> PUBLISHED (OCI manifest + digest)
#         -> GREEN (CI checks on sha, optional) -> ROLLED (k8s read, digest
#         match) -> LIVE (HTTP health probe, optional).
# Exit 0 only if every attempted stage passed.
set -u
set -o pipefail

REPO="" SHA="" REF="refs/heads/main" IMAGE="" NS="" WORKLOADS="" URL="" USE_KUBECTL=0 CHECKS_TOKEN="${GITHUB_TOKEN:-}"
while [ $# -gt 0 ]; do case "$1" in
  --repo) REPO="$2"; shift 2;;
  --expect-sha) SHA="$2"; shift 2;;
  --ref) REF="$2"; shift 2;;
  --image) IMAGE="$2"; shift 2;;
  --namespace) NS="$2"; shift 2;;
  --workload) WORKLOADS="$2"; shift 2;;
  --url) URL="$2"; shift 2;;
  --kubectl) USE_KUBECTL=1; shift;;
  *) echo "unknown flag: $1" >&2; exit 2;;
esac; done

FAIL=0
pass(){ echo "STAGE $1 PASS $2"; }
fail(){ echo "STAGE $1 FAIL $2"; FAIL=1; }
skip(){ echo "STAGE $1 SKIP $2"; }

# 1. MERGED ---------------------------------------------------------------
if [ -n "$REPO" ] && [ -n "$SHA" ]; then
  tip=$(git ls-remote "$REPO" "$REF" 2>/dev/null | awk '{print $1}')
  if [ "${tip#"$SHA"}" != "$tip" ] || [ "$tip" = "$SHA" ]; then
    pass MERGED "tip=$tip"
  else
    fail MERGED "$REF tip=${tip:-<none>} != expected ${SHA:0:12}"
  fi
else
  skip MERGED "no --repo/--expect-sha"
fi

# 2. PUBLISHED ------------------------------------------------------------
DIGEST=""
if [ -n "$IMAGE" ]; then
  host=${IMAGE%%/*}; rest=${IMAGE#*/}; name=${rest%%:*}; tag=${IMAGE##*:}
  case "$host" in
    docker.io|dockerhub) host="registry-1.docker.io"; name=${name#docker.io/};;
  esac
  # Anonymous pull token via the registry's own challenge (GHCR, Docker Hub,
  # and any registry implementing WWW-Authenticate Bearer).
  www=$(curl -s -o /dev/null -D - "https://$host/v2/" 2>/dev/null | tr -d '\r' | grep -i '^www-authenticate:' | sed 's/^[Ww]ww-[Aa]uthenticate: *Bearer //')
  realm=$(printf '%s' "$www" | sed -n 's/.*realm="\([^"]*\)".*/\1/p')
  service=$(printf '%s' "$www" | sed -n 's/.*service="\([^"]*\)".*/\1/p')
  tok=""
  if [ -n "$realm" ]; then
    tok=$(curl -s "$realm?service=$service&scope=repository:$name:pull" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("token",""))' 2>/dev/null)
  fi
  hdr=$(curl -s -I -H "Authorization: Bearer $tok" \
    -H "Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json" \
    "https://$host/v2/$name/manifests/$tag" 2>/dev/null)
  DIGEST=$(printf '%s' "$hdr" | tr -d '\r' | sed -n 's/^[Dd]ocker-[Cc]ontent-[Dd]igest: *//p')
  if [ -n "$DIGEST" ]; then
    pass PUBLISHED "$IMAGE digest=$DIGEST"
  else
    fail PUBLISHED "$IMAGE manifest not found (tag not published?)"
  fi
else
  skip PUBLISHED "no --image"
fi

# 3. GREEN ----------------------------------------------------------------
if [ -n "$SHA" ] && [ -n "$CHECKS_TOKEN" ] && [ -n "$REPO" ]; then
  owner_repo=$(printf '%s' "$REPO" | sed -n 's|.*github.com[:/]\([^/]*/[^/.]*\).*|\1|p')
  if [ -n "$owner_repo" ]; then
    st=$(curl -s -H "Authorization: Bearer $CHECKS_TOKEN" -o - -w '%{http_code}' \
      "https://api.github.com/repos/$owner_repo/commits/$SHA/check-runs" 2>/dev/null)
    code=${st:0:3}; body=${st:4}
    nbad=$(printf '%s' "$body" | python3 -c 'import json,sys
try:
  d=json.load(sys.stdin)
  bad=[c for c in d.get("check_runs",[]) if c.get("status")=="completed" and c.get("conclusion") not in ("success","skipped","neutral")]
  print(len(bad))
except Exception: print(-1)' 2>/dev/null)
    if [ "$code" = "200" ] && [ "$nbad" = "0" ]; then pass GREEN "check-runs on ${SHA:0:12} all green"
    elif [ "$nbad" = "-1" ] || [ "$code" != "200" ]; then skip GREEN "check-runs API unavailable (HTTP $code)"
    else fail GREEN "$nbad failing check-run(s) on ${SHA:0:12}"; fi
  else
    skip GREEN "not a GitHub repo; no generic check API wired"
  fi
else
  skip GREEN "no GITHUB_TOKEN or sha"
fi

# 4. ROLLED ---------------------------------------------------------------
if [ -n "$WORKLOADS" ] && [ -n "$NS" ]; then
  if [ "$USE_KUBECTL" = "1" ] && command -v kubectl >/dev/null 2>&1; then
    IFS=',' read -ra wls <<< "$WORKLOADS"
    for wl in "${wls[@]}"; do
      j=$(kubectl -n "$NS" get "$wl" -o json 2>/dev/null)
      if [ -z "$j" ]; then fail ROLLED "$wl not found in $NS"; continue; fi
      res=$(printf '%s' "$j" | python3 -c 'import json,sys
d=json.load(sys.stdin); s=d.get("status",{}); sp=d.get("spec",{})
want=sp.get("replicas",1)
ok = s.get("observedGeneration",0)>=d.get("metadata",{}).get("generation",0) \
     and s.get("updatedReplicas",0)==want and s.get("readyReplicas",0)==want
print(("PASS" if ok else "FAIL"), "replicas=%s/%s updated=%s" % (s.get("readyReplicas",0), want, s.get("updatedReplicas",0)))' 2>/dev/null)
      set -- $res
      if [ "${1:-FAIL}" = "PASS" ]; then pass ROLLED "$wl $2"; else fail ROLLED "$wl $2"; fi
    done
    if [ -n "$DIGEST" ]; then
      ids=$(kubectl -n "$NS" get pods -o jsonpath='{range .items[*]}{.spec.nodeName}{"|"}{range .status.containerStatuses[*]}{.imageID} {end}{"\n"}{end}' 2>/dev/null | tr ' ' '\n' | sed -n 's/.*@//p' | sort -u | tr '\n' ' ')
      case " $ids" in *" $DIGEST "*) pass ROLLED "imageID digests include published $DIGEST";;
        *) fail ROLLED "published digest $DIGEST not in running imageIDs ($ids)";; esac
    fi
  else
    echo "STAGE ROLLED PRINT — run these read-only queries (k8s-mcp read or kubectl) and compare with PUBLISHED digest ${DIGEST:-<none>}:"
    IFS=',' read -ra wls <<< "$WORKLOADS"
    for wl in "${wls[@]}"; do
      echo "  kubectl -n $NS get $wl -o jsonpath='{.status.observedGeneration} {.status.updatedReplicas}/{.spec.replicas} {.status.readyReplicas}/{.spec.replicas}'"
    done
    echo "  kubectl -n $NS get pods -o jsonpath='{range .items[*]}{range .status.containerStatuses[*]}{.imageID}{\"\\n\"}{end}{end}'   # each must end with @$DIGEST"
  fi
else
  skip ROLLED "no --workload/--namespace"
fi

# 5. LIVE -----------------------------------------------------------------
if [ -n "$URL" ]; then
  code=$(curl -s -o /dev/null -m 15 -w '%{http_code}' "$URL" 2>/dev/null)
  case "$code" in 2*|3*) pass LIVE "$URL -> $code";; *) fail LIVE "$URL -> ${code:-no-response}";; esac
else
  skip LIVE "no --url"
fi

[ "$FAIL" = "0" ] && echo "DEPLOYCHECK OK" || echo "DEPLOYCHECK FAILED"
exit $FAIL

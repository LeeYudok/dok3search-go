#!/usr/bin/env bash
# Run only on a reviewed checkout. Selected examples execute as shell code.
set -euo pipefail
cd "$(dirname "$0")/.."
for tool in go jq openssl curl; do command -v "$tool" >/dev/null; done
for key in ${!DOK3_@}; do unset "$key"; done
work=$(mktemp -d)
export TMPDIR="$work"
cleanup() {
    if [[ -n ${server_pid:-} ]]; then
        kill "$server_pid" 2>/dev/null || true
        wait "$server_pid" 2>/dev/null || true
    fi
    rm -rf -- "$work"
}
trap cleanup EXIT

# Pick a random test port. Refuse to send mutations if our server exits at startup.
port=$((20000 + RANDOM))
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
curl() { command curl --fail --max-time 15 "$@"; }
example() {
    echo "Checking $1/$2"
    awk -v marker="<!-- check: $2 -->" '
        $0 == marker { found++; getline; if ($0 != "```sh") exit 1; active=1; next }
        active && $0 == "```" { active=0; next }
        active { print }
        END { if (found != 1 || active) exit 1 }
    ' "docs/$1.md" > "$work/example"
    sed "s/18273/$port/g" "$work/example" > "$work/run"
    # shellcheck disable=SC1091
    source "$work/run" > "$work/output"
}
check() {
    jq -es "$1" "$work/output" >/dev/null || { echo "Assertion failed: $1" >&2; exit 1; }
}
ready() {
    for ((attempt=0; attempt<100; attempt++)); do
        kill -0 "$server_pid"
        if grep -q "listening on $base" "$work/output" && curl -s "$base/health/ready" >/dev/null; then return; fi
        sleep 0.1
    done
    echo "No readiness signal from $base" >&2
    exit 1
}

example quickstart start
ready
example quickstart ready
check '.[0].status=="ready" and .[0].document_count==1 and .[1].total_hits==1 and .[1].hits[0].document_id=="local-markdown:runbook.md" and .[1].hits[0].matched_section_id=="runbook"'
example quickstart section
check '.[0].text=="Restart quartzengine on Friday." and .[0].citation.line_start==1 and .[0].citation.line_end==4'
for query in filter phrase; do
    example search "$query"
    check '.[0].total_hits==1 and .[0].hits[0].title=="Runbook"'
done
example search detail
check '.[0].revision_id==.[1].source_revision and .[1].citation.section=="runbook"'
example search files
check '.[0].unmatched==[] and (.[0].files[0].body|contains("Friday"))'
example sources register
check '.[0].is_admin and .[2].document_count==1 and .[3].total_hits==1'
example sources refresh
check '.[0].state=="succeeded" and .[1].total_hits==1 and .[2].total_hits==1'
example operations health
grep -q '"status":"ready"' "$work/output"
example operations jobs
check '.[0].sources|length==2'
example rest analysis
check '.[0].total_hits==1 and (.[1].terms|length>0) and (.[2].recommendations|type=="array")'
example rest mutation
check '.[0].id=="manual-demo" and .[2].tags==["demo"]'
example agents stdio
check 'length==10 and all(.[]; .error==null and .result.isError!=true) and .[0].result.protocolVersion=="2025-11-25" and (.[1].result.tools|length==8) and .[2].result.structuredContent.total_hits==1 and
    .[3].result.structuredContent.citation.section=="runbook" and
    .[4].result.structuredContent.sections[0].section_id=="runbook" and
    .[5].result.structuredContent.total_documents==1 and
    all(.[6:9][]; .result.structuredContent.total_hits==1) and
    (.[9].result.structuredContent|.document_id=="local-markdown:runbook.md" and .format=="markdown" and .returned_chars==20 and .next_start_index==20)'
example agents acp
check '.[0].search.total_hits>0 and .[1].document.title=="Runbook" and .[2].section.citation.section=="runbook" and .[3].fetch.document_id=="local-markdown:runbook.md" and .[3].fetch.next_start_index==20'
example rest audit
check '.[0].status=="ready" and .[1].total_documents>=2 and .[2].state=="succeeded"'
example rest cleanup
check '.[0].deleted and .[1].deleted and .[2].total_hits==1'
example quickstart stop
unset server_pid
example configuration restart
ready
example configuration bearer
check '.[0].subject=="reader" and .[0].is_admin==false'
for route in api/v1/auth/me mcp; do
    status=$(command curl -sS --max-time 5 -o /dev/null -w '%{http_code}' "$base/$route")
    [[ $status == 401 ]] || { echo "$route: expected 401, got $status"; exit 1; }
done
example agents http
check '(.[0].result.tools|length==8) and .[1].name=="dok3search" and .[2].result.status.state=="completed" and .[2].result.artifacts[0].parts[0].data.total_hits>0'
curl -s "$base/llms.txt" > "$work/llms"
test -s "$work/llms"
status=$(command curl -sS --max-time 5 -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $MCP_KEY" "$base/mcp")
[[ $status == 405 ]] || { echo "GET /mcp: expected 405, got $status"; exit 1; }
echo "Manual checks passed"

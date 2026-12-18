#!/usr/bin/env bash
set -euo pipefail

DAYS="${1:-30}"
BASE="${TAILCONNECT_STATS_URL:-https://stats.tailconnect.com}"
PASS_ITEM="${TAILCONNECT_STATS_PASS_ITEM:-TailConnect stats worker ADMIN_TOKEN}"
if [[ -z "${TAILCONNECT_STATS_ADMIN_TOKEN:-}" ]] && command -v pass-cli >/dev/null 2>&1; then
  TAILCONNECT_STATS_ADMIN_TOKEN="$(pass-cli item view --vault-name "${TAILCONNECT_STATS_PASS_VAULT:-Personal}" --item-title "$PASS_ITEM" --field password 2>/dev/null || true)"
fi
if [[ -z "${TAILCONNECT_STATS_ADMIN_TOKEN:-}" ]]; then
  echo "Set TAILCONNECT_STATS_ADMIN_TOKEN, or sign in to pass-cli with the \"$PASS_ITEM\" item available." >&2
  exit 2
fi
if ! [[ "$DAYS" =~ ^[0-9]+$ ]]; then
  echo "Usage: $0 [days]" >&2
  exit 2
fi

REPORT="$(curl -fsS -H "Authorization: Bearer ${TAILCONNECT_STATS_ADMIN_TOKEN}" "${BASE}/v1/admin/report?days=${DAYS}")"
if [[ "${2:-}" == "--json" ]]; then
  printf '%s\n' "$REPORT"
  exit 0
fi

printf '%s' "$REPORT" | jq -r '
  "Report since \(.since)\n",
  "Crashes (\(.crashes | length) groups)",
  (.crashes[] | "  \(.count)x  \(.component)/\(.kind)  \(.error_class)  [\(.fingerprint)]  last \(.last_seen_day)",
    "      versions: \(.versions | to_entries | map("\(.key)=\(.value)") | join(", "))  os: \(.os | to_entries | map("\(.key)=\(.value)") | join(", "))",
    (.frames[:6][] | "      at \(.)")),
  "\nPage views",
  (.site.pageviews | to_entries | sort_by(-.value)[] | "  \(.value)  \(.key)"),
  "\nReferrers",
  (.site.referrers | to_entries | sort_by(-.value)[:15][] | "  \(.value)  \(.key)"),
  "\nDownload clicks on the website",
  (.site.download_clicks | to_entries | sort_by(-.value)[] | "  \(.value)  \(.key)")
'

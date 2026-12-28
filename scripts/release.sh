#!/usr/bin/env bash
# Geführtes Release. Aufruf über "make release".
#
# Ohne Bestätigung wird nichts hochgeladen. Benötigt nur git und curl;
# getestet und gebaut wird auf GitHub.
set -euo pipefail
cd "$(dirname "$0")/.."

REPO=tna76874/jellyfin-dlna
BRANCH=main
API=${RELEASE_API:-https://api.github.com/repos/$REPO}
POLL=${RELEASE_POLL:-30}
ACTIONS=https://github.com/$REPO/actions

ok() { printf '  \033[32m✓\033[0m %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }
step() { printf '\n\033[1m%s\033[0m\n' "$*"; }
die() {
	printf '\n  \033[31m✗ %s\033[0m\n' "$1" >&2
	shift
	local line
	for line in "$@"; do printf '    %s\n' "$line" >&2; done
	exit 1
}

confirm() {
	local answer=
	read -rp "  $1 [j/N] " answer || true
	case "$answer" in
	j | J | ja | Ja | JA) return 0 ;;
	*) return 1 ;;
	esac
}

latest_tag() {
	git tag --list 'v*' --sort=-v:refname | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | head -n1 || true
}

changes() {
	if [ -n "$1" ]; then
		git log --no-merges --format='%s' "$1..HEAD"
	else
		git log --no-merges --format='%s'
	fi
}

# ci_state COMMIT WORKFLOW: success, failure, pending, none oder unknown
ci_state() {
	local json
	if ! json=$(curl -fsS --max-time 20 "$API/actions/workflows/$2/runs?head_sha=$1&per_page=1" 2>/dev/null); then
		echo unknown
		return
	fi
	json=$(printf '%s' "$json" | tr -d '\n ')
	case "$json" in
	*'"total_count":0'*) echo none ;;
	*'"conclusion":"success"'*) echo success ;;
	*'"conclusion":null'*) echo pending ;;
	*'"conclusion":"'*) echo failure ;;
	*) echo unknown ;;
	esac
}

# wait_ci COMMIT WORKFLOW: wartet auf ein Ergebnis, höchstens 40 Abfragen
wait_ci() {
	local state=none i
	for i in $(seq 40); do
		state=$(ci_state "$1" "$2")
		case "$state" in success | failure) break ;; esac
		# Taucht kein Lauf auf, kommt nach ein paar Abfragen auch keiner mehr.
		if [ "$state" = none ] && [ "$i" -gt 5 ]; then break; fi
		printf '    warte auf GitHub (%s) ...\n' "$state" >&2
		sleep "$POLL"
	done
	echo "$state"
}

sync_check() {
	local here behind ahead
	here=$(git branch --show-current)
	[ "$here" = "$BRANCH" ] || die "Du bist auf '${here:-keinem Branch}', Releases gehen nur von '$BRANCH'." \
		"Abhilfe: git switch $BRANCH"
	ok "Branch $BRANCH"

	if [ -n "$(git status --porcelain)" ]; then
		git status --short | sed 's/^/    /'
		die "Es gibt Änderungen, die nicht committet sind." \
			"Übernehmen: git add -A && git commit -m \"Beschreibung\"" \
			"Danach noch einmal: make release"
	fi
	ok "Alles committet"

	git fetch --quiet --tags origin || die "GitHub ist nicht erreichbar oder der SSH-Schlüssel fehlt." \
		"Test: ssh -T git@github.com"
	behind=$(git rev-list --count "HEAD..origin/$BRANCH")
	ahead=$(git rev-list --count "origin/$BRANCH..HEAD")
	[ "$behind" = 0 ] || die "Auf GitHub liegen $behind neuere Commits." \
		"Abhilfe: git pull --rebase" "Danach noch einmal: make release"
	if [ "$ahead" != 0 ]; then
		info "$ahead Commit(s) sind noch nicht auf GitHub:"
		git log --format='%h %s' "origin/$BRANCH..HEAD" | sed 's/^/      /'
		confirm "Jetzt hochladen?" || die "Abgebrochen, nichts hochgeladen."
		git push --quiet origin "$BRANCH" || die "Hochladen gescheitert."
	fi
	ok "Stand ist auf GitHub"
}

show_status() {
	local last
	last=$(latest_tag)
	echo "Letzte Version:      ${last:-noch keine}"
	echo "Commits seitdem:     $(changes "$last" | wc -l)"
	echo "Nicht committet:     $(git status --porcelain | wc -l) Datei(en)"
	echo "Tests dieses Stands: $(ci_state "$(git rev-parse HEAD)" ci.yml)"
}

# choose_version LETZTE: setzt NEW
choose_version() {
	local a b c choice
	if [ -z "$1" ]; then
		NEW=v1.0.0
		info "Erstes Release: $NEW"
		return
	fi
	IFS=. read -r a b c <<<"${1#v}"
	info "Aktuell: $1"
	info "1) v$a.$b.$((c + 1))  Fehler behoben, sonst alles wie bisher"
	info "2) v$a.$((b + 1)).0  neue Funktion"
	info "3) v$((a + 1)).0.0  Umbruch, z. B. Konfiguration muss angepasst werden"
	while :; do
		read -rp "  Auswahl [1]: " choice || die "Abgebrochen, nichts veröffentlicht."
		case "${choice:-1}" in
		1) NEW=v$a.$b.$((c + 1)) ;;
		2) NEW=v$a.$((b + 1)).0 ;;
		3) NEW=v$((a + 1)).0.0 ;;
		*)
			info "Bitte 1, 2 oder 3 eingeben."
			continue
			;;
		esac
		return
	done
}

main() {
	if [ "${1:-}" = --status ]; then
		show_status
		return
	fi

	step "1/4  Prüfen"
	sync_check
	local head last
	head=$(git rev-parse HEAD)
	last=$(latest_tag)
	if [ -n "$last" ] && [ "$(git rev-list -n1 "$last")" = "$head" ]; then
		die "Dieser Stand hat bereits die Version $last, es gibt nichts Neues."
	fi
	case "$(wait_ci "$head" ci.yml)" in
	success) ok "Tests auf GitHub bestanden" ;;
	failure) die "Die Tests auf GitHub sind fehlgeschlagen." "Details: $ACTIONS" ;;
	*) die "Kein Testergebnis von GitHub erhalten." "Nachsehen: $ACTIONS" "Danach noch einmal: make release" ;;
	esac

	step "2/4  Änderungen seit ${last:-Beginn}"
	changes "$last" | sed -n '1,20s/^/    - /p'

	step "3/4  Version wählen"
	choose_version "$last"

	step "4/4  Veröffentlichen"
	info "$NEW wird öffentlich. Geräte mit Auto-Update installieren sie in der"
	info "nächsten Nacht. Korrigieren geht danach nur mit einer neuen Version."
	confirm "$NEW jetzt veröffentlichen?" || die "Abgebrochen, nichts veröffentlicht."
	# Das Tag entsteht direkt auf GitHub. Scheitert das, bleibt lokal nichts zurück.
	git push --quiet origin "$head:refs/tags/$NEW" || die "Hochladen gescheitert, nichts veröffentlicht." \
		"Danach noch einmal: make release"
	git fetch --quiet --tags origin || true
	ok "$NEW angelegt, GitHub testet und baut (einige Minuten, Strg+C schadet nicht)"
	case "$(wait_ci "$head" release.yml)" in
	success)
		ok "Fertig: https://github.com/$REPO/releases/tag/$NEW"
		info "Sofort auf dem Pi installieren: sudo jellyfin-dlna update"
		;;
	failure)
		die "Der Release-Bau ist fehlgeschlagen, es wurde nichts ausgeliefert." "Details: $ACTIONS" \
			"Bei einer Störung dort 'Re-run failed jobs' wählen. Sonst Fehler beheben," \
			"committen und mit 'make release' die nächste Version erstellen."
		;;
	*) info "Noch kein Ergebnis. Nachsehen: $ACTIONS" ;;
	esac
}

main "$@"

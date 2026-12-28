#!/usr/bin/env bash
# Installiert jellyfin-dlna als systemd-Dienst (Raspberry Pi OS, Debian, Ubuntu).
#
#   curl -fsSL https://raw.githubusercontent.com/tna76874/jellyfin-dlna/main/install.sh | sudo bash
#
# Erneutes Ausführen aktualisiert Binary und Units, die Konfiguration bleibt.
set -euo pipefail

REPO=tna76874/jellyfin-dlna
BIN=/usr/local/bin/jellyfin-dlna
ETC=/etc/jellyfin-dlna
CONF=$ETC/config.json
UNITS=/etc/systemd/system
SVC=jellyfin-dlna
SELF_DIR=

usage() {
	cat <<EOF
Aufruf: sudo ./install.sh [Optionen]
  --binary DATEI      lokales Binary statt Download verwenden
  --version vX.Y.Z    bestimmte Version laden (Standard: neueste)
  --no-auto-update    täglichen Update-Timer nicht aktivieren
  --uninstall         Dienst und Binary entfernen, Konfiguration behalten
  --purge             wie --uninstall, dazu Konfiguration, Daten und Benutzer

Ohne Rückfragen: Werte als Umgebungsvariablen setzen, z. B.
  sudo JFDLNA_USERNAME=tv JFDLNA_PASSWORD=... JFDLNA_JELLYFIN_URL=http://127.0.0.1:8096 ./install.sh
EOF
}

say() { printf '==> %s\n' "$*"; }
die() { printf 'Fehler: %s\n' "$*" >&2; exit 1; }

fetch() { curl -fsSL --proto '=https' --retry 5 --retry-delay 2 --connect-timeout 15 -o "$2" "$1"; }

detect_asset() {
	local bits
	bits=$(getconf LONG_BIT)
	case "$(uname -m)" in
	# 64-Bit-Kernel mit 32-Bit-System kommt auf dem Pi häufig vor.
	aarch64) if [ "$bits" = 64 ]; then echo linux_arm64; else echo linux_armv7; fi ;;
	armv7l | armv8l) echo linux_armv7 ;;
	armv6l) echo linux_armv6 ;;
	x86_64) echo linux_amd64 ;;
	*) die "Architektur $(uname -m) wird nicht unterstützt" ;;
	esac
}

# get_file NAME ZIEL: Datei neben diesem Skript oder aus dem Release.
get_file() {
	if [ -n "$SELF_DIR" ] && [ -f "$SELF_DIR/deploy/$1" ]; then
		cp "$SELF_DIR/deploy/$1" "$2"
	else
		fetch "$BASE/$1" "$2"
	fi
}

uninstall() {
	systemctl disable --now $SVC-update.timer $SVC.service 2>/dev/null || true
	rm -f "$UNITS/$SVC.service" "$UNITS/$SVC-update.service" "$UNITS/$SVC-update.timer"
	rm -f "$BIN" "$BIN.old" "$BIN.skip"
	systemctl daemon-reload
	if [ "$1" = purge ]; then
		rm -rf "$ETC" /var/lib/jellyfin-dlna
		if id $SVC >/dev/null 2>&1; then userdel $SVC; fi
		say "Vollständig entfernt."
	else
		say "Entfernt. Konfiguration bleibt in $ETC."
	fi
}

# ask VARIABLE FRAGE STANDARD [geheim]: fragt nur, wenn die Variable fehlt.
ask() {
	local var=$1 prompt=$2 default=$3 value=
	[ -z "${!var:-}" ] || return 0
	if [ "${4:-}" = geheim ]; then
		read -rsp "$prompt: " value </dev/tty
		echo >/dev/tty
	else
		read -rp "$prompt${default:+ [$default]}: " value </dev/tty
	fi
	export "$var=${value:-$default}"
}

# ask_number VARIABLE FRAGE STANDARD MIN MAX: wiederholt bei Fehleingaben.
ask_number() {
	local var=$1
	[ -z "${!var:-}" ] || return 0
	while :; do
		ask "$var" "$2" "$3"
		if [[ ${!var} =~ ^[0-9]{1,7}$ ]] && [ "$((10#${!var}))" -ge "$4" ] && [ "$((10#${!var}))" -le "$5" ]; then return; fi
		echo "    Bitte nur eine Zahl von $4 bis $5 eingeben, ohne Einheit." >/dev/tty
		unset "$var"
	done
}

default_interface() { ip -4 route show default 2>/dev/null | sed -n 's/.* dev \([^ ]*\).*/\1/p' | head -n1; }

configure() {
	if [ -f "$CONF" ]; then
		say "Vorhandene Konfiguration bleibt: $CONF"
		return
	fi
	if [ -z "${JFDLNA_USERNAME:-}${JFDLNA_API_KEY:-}" ]; then
		if ! { : </dev/tty; } 2>/dev/null; then
			die "keine Konfiguration und kein Terminal für Rückfragen, bitte JFDLNA_... setzen (siehe --help)"
		fi
		say "Einrichtung (Enter übernimmt den Vorschlag)"
		ask JFDLNA_JELLYFIN_URL "Jellyfin-URL aus Sicht dieses Rechners" http://127.0.0.1:8096
		ask JFDLNA_USERNAME "Jellyfin-Benutzer" ""
		ask JFDLNA_PASSWORD "Jellyfin-Passwort (unsichtbar)" "" geheim
		ask JFDLNA_INTERFACE "LAN-Interface zum Fernseher" "$(default_interface)"
		ask JFDLNA_FRIENDLY_NAME "Anzeigename am Fernseher" Jellyfin
		ask_number JFDLNA_MAX_BITRATE_KBPS "Höchstbitrate in kbit/s (etwa 80 % des Uploads am Jellyfin-Standort)" 10000 500 1000000
		ask_number JFDLNA_BUFFER_MB "Puffer je Stream in MB, gleicht Aussetzer der Leitung aus (Enter genügt)" 32 0 1024
	fi
	"$BIN" init-config -output "$CONF"
	say "Konfiguration geschrieben: $CONF"
}

main() {
	local binary='' version='' auto_update=1 remove=''
	while [ $# -gt 0 ]; do
		case "$1" in
		--binary) binary=${2:?--binary braucht eine Datei}; shift ;;
		--version) version=${2:?--version braucht eine Version}; shift ;;
		--no-auto-update) auto_update=0 ;;
		--uninstall) remove=keep ;;
		--purge) remove=purge ;;
		-h | --help) usage; exit 0 ;;
		*) usage >&2; exit 2 ;;
		esac
		shift
	done
	[ "$(id -u)" = 0 ] || die "bitte mit sudo ausführen"
	[ -d /run/systemd/system ] || die "systemd läuft hier nicht"
	if [ -n "$remove" ]; then
		uninstall "$remove"
		return
	fi

	if [ -f "${BASH_SOURCE[0]:-}" ]; then SELF_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); fi
	if [ -n "$version" ]; then
		BASE=https://github.com/$REPO/releases/download/v${version#v}
	else
		BASE=https://github.com/$REPO/releases/latest/download
	fi
	TMP=$(mktemp -d)
	trap 'rm -rf "$TMP"' EXIT

	if [ -n "$binary" ]; then
		cp "$binary" "$TMP/bin"
	else
		command -v curl >/dev/null || die "curl fehlt: sudo apt install curl"
		local asset
		asset=jellyfin-dlna_$(detect_asset)
		say "Lade $asset"
		fetch "$BASE/$asset" "$TMP/bin" || die "Download fehlgeschlagen. Gibt es schon ein Release?"
		fetch "$BASE/SHA256SUMS" "$TMP/sums"
		(cd "$TMP" && awk -v f="$asset" '$2 == f { print $1 "  bin" }' sums >sum && [ -s sum ] && sha256sum -c --quiet sum) ||
			die "Prüfsumme stimmt nicht"
	fi
	chmod 755 "$TMP/bin"
	"$TMP/bin" version || die "Binary läuft auf diesem System nicht"
	local f
	for f in $SVC.service $SVC-update.service $SVC-update.timer; do get_file "$f" "$TMP/$f"; done

	# Ab hier wird das System verändert.
	if ! id $SVC >/dev/null 2>&1; then
		useradd --system --user-group --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin $SVC
	fi
	# Erst daneben ablegen, dann umbenennen: geht auch bei laufendem Dienst.
	install -m 755 "$TMP/bin" "$BIN.new"
	mv -f "$BIN.new" "$BIN"
	rm -f "$BIN.skip"
	install -d -m 750 -o root -g $SVC "$ETC"
	configure
	chown root:$SVC "$CONF"
	chmod 640 "$CONF"
	for f in $SVC.service $SVC-update.service $SVC-update.timer; do install -m 644 "$TMP/$f" "$UNITS/$f"; done
	systemctl daemon-reload

	say "Prüfe Konfiguration und Verbindung"
	"$BIN" check -config "$CONF" ||
		say "Noch nicht alles erreichbar. Der Dienst startet trotzdem und versucht es weiter."

	systemctl enable $SVC.service
	systemctl restart $SVC.service || {
		journalctl -u $SVC -n 20 --no-pager >&2 || true
		die "Dienst startet nicht"
	}
	if [ "$auto_update" = 1 ]; then
		systemctl enable --now $SVC-update.timer
	else
		systemctl disable --now $SVC-update.timer 2>/dev/null || true
	fi

	say "Fertig. Der Dienst startet ab jetzt bei jedem Booten."
	echo "    Status:        systemctl status $SVC"
	echo "    Log:           journalctl -u $SVC -f"
	echo "    Einstellungen: sudo jellyfin-dlna set (zeigt alle, auch zum Ändern)"
	echo "    Update:        sudo jellyfin-dlna update"
}

main "$@"

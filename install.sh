#!/usr/bin/env bash
# Installiert jellyfin-dlna als systemd-Dienst (Raspberry Pi OS, Debian, Ubuntu).
#
#   curl -fsSL https://raw.githubusercontent.com/tna76874/jellyfin-dlna/main/install.sh | sudo bash
#
# Erneutes Ausführen ist gefahrlos: Vorhandenes bleibt, wird auf Nachfrage
# angepasst oder nach einer Sicherung zurückgesetzt.
set -euo pipefail

REPO=tna76874/jellyfin-dlna
BIN=/usr/local/bin/jellyfin-dlna
ETC=/etc/jellyfin-dlna
CONF=$ETC/config.json
UNITS=/etc/systemd/system
SVC=jellyfin-dlna
UFW_APPS=/etc/ufw/applications.d
NEW=$ETC/.config.json.new
SELF_DIR=

usage() {
	cat <<EOF
Aufruf: sudo ./install.sh [Optionen]
  --binary DATEI      lokales Binary statt Download verwenden
  --version vX.Y.Z    bestimmte Version laden (Standard: neueste)
  --auto-update       täglichen Update-Timer aktivieren (Standard bei Neuinstallation)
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
	if command -v ufw >/dev/null && [ -f "$UFW_APPS/$SVC" ]; then
		fw_delete ""
		rm -f "$UFW_APPS/$SVC"
	fi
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

# have_tty: Kann jemand antworten?
have_tty() { { : </dev/tty; } 2>/dev/null; }

# yes_no FRAGE: Enter bedeutet Ja.
yes_no() {
	local a=
	read -rp "$1 [J/n]: " a </dev/tty || return 1
	case "$a" in '' | j | J | ja | Ja | JA) return 0 ;; *) return 1 ;; esac
}

default_interface() { ip -4 route show default 2>/dev/null | sed -n 's/.* dev \([^ ]*\).*/\1/p' | head -n1; }

# backup DATEI: sichert eine vorhandene Datei, nur für root lesbar.
backup() {
	local copy
	copy=$ETC/backup/$(basename "$1").$(date +%Y%m%d-%H%M%S)
	install -d -m 700 "$ETC/backup"
	install -m 600 "$1" "$copy"
	say "Vorige Fassung gesichert: $copy"
}

# install_managed QUELLE ZIEL: schreibt nur bei Änderungen und sichert vorher.
install_managed() {
	if [ -f "$2" ]; then
		if cmp -s "$1" "$2"; then return 0; fi
		backup "$2"
	fi
	install -m 644 "$1" "$2"
}

# value NAME: Wert aus der Konfiguration
value() { "$BIN" set -config "$CONF" "$1" 2>/dev/null; }

# change NAME FRAGE [geheim]: ändert einen Wert in $NEW, Enter behält ihn.
# Ohne PATH findet das Binary systemctl nicht und startet den Dienst nicht
# nach jeder einzelnen Antwort neu.
change() {
	local cur='' answer
	while :; do
		if [ "${3:-}" = geheim ]; then
			read -rsp "$2 [unverändert]: " answer </dev/tty
			echo >/dev/tty
			[ -n "$answer" ] || return 0
			if printf '%s\n' "$answer" | PATH=/nonexistent "$BIN" set -config "$NEW" "$1" >/dev/null; then return 0; fi
		else
			cur=$("$BIN" set -config "$NEW" "$1")
			read -rp "$2 [$cur]: " answer </dev/tty
			[ -n "$answer" ] || return 0
			if PATH=/nonexistent "$BIN" set -config "$NEW" "$1" "$answer" >/dev/null; then return 0; fi
		fi
		echo "    Bitte noch einmal, Enter behält den alten Wert." >/dev/tty
	done
}

adjust_config() {
	install -m 600 "$CONF" "$NEW"
	say "Anpassen (Enter behält den Wert in Klammern)"
	change jellyfin_url "Jellyfin-URL aus Sicht dieses Rechners"
	if grep -q '"api_key": "..*"' "$NEW"; then
		change api_key "API-Key (unsichtbar)" geheim
	else
		change username "Jellyfin-Benutzer"
		change password "Jellyfin-Passwort (unsichtbar)" geheim
	fi
	change interface "LAN-Interface zum Fernseher"
	change http_port "Port für den Fernseher"
	change friendly_name "Anzeigename am Fernseher"
	change max_bitrate_kbps "Höchstbitrate in kbit/s (etwa 80 % des Uploads am Jellyfin-Standort)"
	change buffer_mb "Puffer je Stream in MB"
	if cmp -s "$NEW" "$CONF"; then
		rm -f "$NEW"
		say "Nichts geändert."
		return
	fi
	backup "$CONF"
	mv -f "$NEW" "$CONF"
	say "Konfiguration angepasst: $CONF"
}

new_config() {
	rm -f "$NEW"
	if [ -n "${JFDLNA_USERNAME:-}${JFDLNA_API_KEY:-}" ]; then
		"$BIN" init-config -output "$NEW"
	else
		have_tty || die "keine Konfiguration und kein Terminal für Rückfragen, bitte JFDLNA_... setzen (siehe --help)"
		say "Einrichtung (Enter übernimmt den Vorschlag)"
		while :; do
			ask JFDLNA_JELLYFIN_URL "Jellyfin-URL aus Sicht dieses Rechners" http://127.0.0.1:8096
			ask JFDLNA_USERNAME "Jellyfin-Benutzer" ""
			ask JFDLNA_PASSWORD "Jellyfin-Passwort (unsichtbar)" "" geheim
			ask JFDLNA_INTERFACE "LAN-Interface zum Fernseher" "$(default_interface)"
			ask JFDLNA_FRIENDLY_NAME "Anzeigename am Fernseher" Jellyfin
			ask_number JFDLNA_MAX_BITRATE_KBPS "Höchstbitrate in kbit/s (etwa 80 % des Uploads am Jellyfin-Standort)" 10000 500 1000000
			ask_number JFDLNA_BUFFER_MB "Puffer je Stream in MB, gleicht Aussetzer der Leitung aus (Enter genügt)" 32 0 1024
			if "$BIN" init-config -output "$NEW"; then break; fi
			say "Bitte noch einmal eingeben."
			unset JFDLNA_JELLYFIN_URL JFDLNA_USERNAME JFDLNA_PASSWORD
		done
	fi
	# Erst jetzt ersetzen: Ein Abbruch davor lässt die alte Fassung stehen.
	if [ -f "$CONF" ]; then backup "$CONF"; fi
	mv -f "$NEW" "$CONF"
	say "Konfiguration geschrieben: $CONF"
}

configure() {
	local answer name
	if [ ! -f "$CONF" ]; then
		new_config
		return
	fi
	if ! have_tty; then
		say "Vorhandene Konfiguration bleibt unverändert: $CONF"
		return
	fi
	say "Es gibt schon eine Konfiguration: $CONF"
	if value http_port >/dev/null; then
		for name in jellyfin_url username interface http_port friendly_name max_bitrate_kbps buffer_mb; do
			printf '    %-18s %s\n' "$name" "$(value $name)"
		done
	else
		echo "    Sie ist beschädigt und nicht lesbar. Empfehlung: 3"
	fi
	echo "    1) So lassen"
	echo "    2) Anpassen, Wert für Wert"
	echo "    3) Zurücksetzen und neu eingeben (die alte wird gesichert)"
	while :; do
		read -rp "Auswahl [1]: " answer </dev/tty
		case "${answer:-1}" in
		1) say "Konfiguration bleibt unverändert." ;;
		2)
			if ! value http_port >/dev/null; then
				echo "    Beschädigt, bitte 3 wählen oder die Datei von Hand reparieren (1)."
				continue
			fi
			adjust_config
			;;
		3) new_config ;;
		*)
			echo "    Bitte 1, 2 oder 3 eingeben."
			continue
			;;
		esac
		return
	done
}

# fw_rules: unsere vorhandenen Freigaben, ohne "ufw" und Kommentar
fw_rules() {
	LC_ALL=C ufw show added 2>/dev/null |
		sed -n "s/^ufw \(allow .*app $SVC\)\( .*\)\{0,1\}$/\1/p; s/^ufw \(allow .*proto igmp\) comment '$SVC'$/\1/p"
}

# has_rule REGEL
has_rule() { [[ $'\n'$(fw_rules)$'\n' == *$'\n'"$1"$'\n'* ]]; }

# fw_delete NETZ: entfernt unsere Freigaben für alle anderen Netze ("" = alle).
fw_delete() {
	local rule words
	while IFS= read -r rule; do
		[ -n "$rule" ] || continue
		if [ -n "$1" ] && [[ $rule == "allow from $1 "* ]]; then continue; fi
		read -ra words <<<"$rule"
		ufw delete "${words[@]}" >/dev/null
		say "Alte Freigabe entfernt: $rule"
	done <<<"$(fw_rules)"
}

# fw_allow REGEL...: legt Freigaben an, gekennzeichnet für die Deinstallation.
fw_allow() {
	local rule words
	for rule in "$@"; do
		read -ra words <<<"$rule"
		ufw "${words[@]}" comment "$SVC" >/dev/null
	done
}

# firewall INTERFACE: legt das ufw-Profil an und bietet die Freigabe an.
firewall() {
	local iface=$1 port net='' rule igmp
	if ! command -v ufw >/dev/null || [ ! -d "$UFW_APPS" ]; then
		say "Firewall: ufw ist nicht installiert, es ist nichts freizugeben."
		echo "    Wird ufw später eingerichtet, dieses Skript noch einmal ausführen."
		return
	fi
	port=$(value http_port) || { say "Firewall übersprungen, die Konfiguration ist nicht lesbar."; return; }
	cat >"$TMP/profile" <<EOF
# Angelegt von install.sh ($REPO)
[$SVC]
title=DLNA-Proxy für Jellyfin
description=SSDP-Suche und Streams für Fernseher im Heimnetz
ports=1900/udp|$port/tcp
EOF
	install_managed "$TMP/profile" "$UFW_APPS/$SVC"
	ufw app update $SVC >/dev/null || true # übernimmt einen geänderten Port

	if [ -n "$iface" ]; then
		net=$(ip -4 route show dev "$iface" proto kernel scope link 2>/dev/null | awk '{ print $1; exit }')
	fi
	if [ -z "$net" ]; then
		say "Firewall: Heimnetz nicht erkannt. Profil liegt bereit, bitte das Skript mit Netzwerk erneut ausführen."
		return
	fi
	rule="allow from $net to any app $SVC"
	# Ohne IGMP vergisst der Router den Pi nach ein paar Minuten und leitet ihm
	# keine Suchanfragen mehr weiter.
	igmp="allow from $net to 224.0.0.0/4 proto igmp"

	if has_rule "$rule" && has_rule "$igmp"; then
		say "Firewall: Freigabe für $net besteht bereits."
	elif has_rule "$rule"; then
		fw_allow "$rule" "$igmp"
		say "Firewall: Freigabe für $net um IGMP ergänzt, damit die Suche dauerhaft klappt."
	elif [[ $(LC_ALL=C ufw status) != "Status: active"* ]]; then
		say "Firewall: ufw ist ausgeschaltet und blockiert nichts, keine Freigabe nötig."
	elif have_tty && yes_no "Firewall: ufw ist aktiv. Zugriff aus dem Heimnetz $net erlauben?"; then
		fw_allow "$rule" "$igmp"
		say "Firewall: Freigabe für $net angelegt."
		fw_delete "$net"
	else
		say "Firewall: ufw ist aktiv, der Zugriff ist NICHT freigegeben. Der Fernseher findet den Server so nicht."
	fi
	cat <<EOF
    Netz von $iface: $net, Ports: 1900/udp und $port/tcp, dazu IGMP
    Freigabe einschalten:
      sudo ufw $rule
      sudo ufw $igmp comment $SVC
    Freigabe ausschalten:
      sudo ufw delete $rule
      sudo ufw delete $igmp
    Prüfen:
      sudo ufw status
EOF
}

main() {
	local binary='' version='' auto_update='' remove=''
	while [ $# -gt 0 ]; do
		case "$1" in
		--binary) binary=${2:?--binary braucht eine Datei}; shift ;;
		--version) version=${2:?--version braucht eine Version}; shift ;;
		--auto-update) auto_update=1 ;;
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
	trap 'rm -rf "$TMP" "$NEW"' EXIT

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
	# Ein bewusst abgeschalteter Update-Timer bleibt abgeschaltet.
	if [ -z "$auto_update" ]; then
		auto_update=1
		if [ -f "$UNITS/$SVC-update.timer" ] && ! systemctl is-enabled --quiet $SVC-update.timer; then auto_update=0; fi
	fi
	for f in $SVC.service $SVC-update.service $SVC-update.timer; do install_managed "$TMP/$f" "$UNITS/$f"; done
	systemctl daemon-reload

	say "Prüfe Konfiguration und Verbindung"
	"$BIN" check -config "$CONF" | tee "$TMP/check" ||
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

	# Dasselbe Interface verwenden, das auch der Dienst wählt.
	firewall "$(sed -n 's/^Netzwerk: *\([^ ,]*\), http.*/\1/p' "$TMP/check")"

	say "Fertig. Der Dienst startet ab jetzt bei jedem Booten."
	echo "    Status:        systemctl status $SVC"
	echo "    Log:           journalctl -u $SVC -f"
	echo "    Einstellungen: sudo jellyfin-dlna set (zeigt alle, auch zum Ändern)"
	echo "    Update:        sudo jellyfin-dlna update"
}

main "$@"

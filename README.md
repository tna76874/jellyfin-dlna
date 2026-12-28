# jellyfin-dlna

Macht einen entfernten Jellyfin-Server für Fernseher sichtbar, die nur DLNA
sprechen. Ein einzelnes Go-Binary läuft auf einem Raspberry Pi im Heimnetz,
meldet sich dort als MediaServer und holt alle Inhalte per HTTP von Jellyfin.

    TV <-- SSDP/SOAP/HTTP im LAN --> jellyfin-dlna <-- TCP-Tunnel --> Jellyfin

Am Jellyfin-Server muss nichts geändert werden, nötig ist nur dessen HTTP-Port.
Der Pi transcodiert nie selbst.

## Installation auf dem Pi

    curl -fsSL https://raw.githubusercontent.com/tna76874/jellyfin-dlna/main/install.sh -o install.sh
    sudo bash install.sh

Das Skript wählt das passende Binary, prüft die Prüfsumme, fragt Jellyfin-URL,
Benutzer, Passwort, Interface und Bitrate ab, legt den Benutzer `jellyfin-dlna`
ohne Root-Rechte an und richtet den systemd-Dienst samt Update-Timer ein.
Das Skript darf beliebig oft laufen. Gibt es schon eine Konfiguration, zeigt es
sie und fragt: so lassen (Enter), Wert für Wert anpassen oder zurücksetzen. Vor
jeder Änderung legt es eine Sicherung in `/etc/jellyfin-dlna/backup` ab. Bricht
man ab, bleibt die alte Konfiguration stehen.

| Option | Wirkung |
|---|---|
| `--binary DATEI` | selbst gebautes Binary statt Download |
| `--version v1.2.3` | bestimmte Version |
| `--no-auto-update` | ohne täglichen Update-Timer |
| `--auto-update` | Update-Timer wieder einschalten (ein abgeschalteter bleibt sonst aus) |
| `--uninstall` | entfernen, Konfiguration behalten |
| `--purge` | alles entfernen |

Empfehlung: In Jellyfin einen eigenen Benutzer ohne Adminrechte anlegen. Der
Fernseher sieht genau das, was dieser Benutzer sehen darf.

### Welches Binary?

Das Installationsskript entscheidet selbst. Von Hand gilt die Ausgabe von
`getconf LONG_BIT` und `uname -m`:

| System | Datei |
|---|---|
| 64 Bit (`64`, `aarch64`) | `jellyfin-dlna_linux_arm64` |
| 32 Bit ab Pi 2 (`32`, `armv7l` oder `aarch64`) | `jellyfin-dlna_linux_armv7` |
| Pi 1, Zero, Zero W (`armv6l`) | `jellyfin-dlna_linux_armv6` |
| PC, Server (`x86_64`) | `jellyfin-dlna_linux_amd64` |

## Konfiguration

Am einfachsten mit dem eingebauten Befehl. Er prüft den Wert, speichert ihn nur,
wenn alles gültig ist, und startet den Dienst neu:

    sudo jellyfin-dlna set                    # alle Einstellungen anzeigen
    sudo jellyfin-dlna set buffer_mb 64       # ändern
    sudo jellyfin-dlna set password           # fragt unsichtbar nach
    sudo jellyfin-dlna set allowed_containers mkv,mp4

Die Werte stehen in `/etc/jellyfin-dlna/config.json`. Jedes Feld lässt sich durch eine
Umgebungsvariable `JFDLNA_<NAME>` überschreiben, z. B. `JFDLNA_HTTP_PORT`.
Listen werden dort mit Komma getrennt.

| Feld | Standard | Bedeutung |
|---|---|---|
| `jellyfin_url` | `http://127.0.0.1:8096` | Adresse aus Sicht des Pi (Tunnel) |
| `username`, `password` | | Anmeldung |
| `api_key`, `user_id` | | Alternative zur Anmeldung |
| `interface` | automatisch | LAN-Interface, z. B. `eth0` oder `wlan0` |
| `http_port` | `8097` | Port für den Fernseher |
| `friendly_name` | `Jellyfin` | Name am Fernseher |
| `state_dir` | `/var/lib/jellyfin-dlna` | enthält nur die Geräte-UUID |
| `mode` | `auto` | `direct`, `transcode` oder `auto` |
| `max_bitrate_kbps` | `10000` | Grenze für Originale (`auto`) und Ziel für Transcodes |
| `buffer_mb` | `32` | Vorauslese-Puffer je Stream im RAM, `0` schaltet ihn ab |
| `max_height` | `1080` | höchste Auflösung |
| `transcode_audio_codec` | `aac` | `aac` (Stereo) oder `ac3` (bis 5.1) |
| `allowed_containers` | `mkv, mp4, ts` | was der Fernseher direkt abspielt |
| `allowed_video_codecs` | `h264, hevc` | |
| `allowed_audio_codecs` | `aac, ac3, eac3, mp3` | |
| `cache_ttl` | `5m` | Gültigkeit der Metadaten |
| `cache_max_items` | `10000` | Obergrenze des Caches |
| `log_level` | `info` | `debug` zeigt alle Anfragen des Fernsehers |

**Bitrate:** Der wichtigste Wert bei langsamer Leitung. Etwa 80 % des Uploads
am Jellyfin-Standort eintragen, bei 10 Mbit/s also `8000`. Filme darüber
rechnet Jellyfin im Modus `auto` herunter.

**Puffer:** Der Proxy lädt voraus und hält den Vorrat im RAM, nie auf der
SD-Karte. Stockt die Leitung, spielt der Fernseher daraus weiter, während der
Proxy die Verbindung neu aufbaut und beim nächsten Byte fortsetzt.

| `buffer_mb` | bei 5 Mbit/s | bei 10 Mbit/s | bei 20 Mbit/s |
|---|---|---|---|
| 32 | 53 s | 26 s | 13 s |
| 64 | 107 s | 53 s | 26 s |
| 128 | 214 s | 107 s | 53 s |

Zu viel einstellen kann man nicht: Alle Puffer zusammen belegen höchstens ein
Viertel des Arbeitsspeichers. Der Vorrat wächst nur, wenn die Leitung im Schnitt
schneller ist als der Film, sonst hilft nur eine kleinere `max_bitrate_kbps`.
Nach dem Spulen füllt er sich neu.

**Modi:** `auto` liefert das Original, wenn Container, Codecs, Auflösung und
Bitrate passen, sonst einen MPEG-TS-Transcode (H.264 mit AAC oder AC3).

### Einschränkungen bei Transcodes

- Die Größe ist unbekannt. Der Proxy kündigt daher keine Byte-Suche an:
  **Spulen geht nicht**, viele Fernseher zeigen auch keine Restzeit.
- Bricht die Verbindung zu Jellyfin ab, endet der Stream. Nur Originale werden
  nahtlos fortgesetzt.
- Nach langem Pausieren kann der Server die Verbindung schließen.

## Betrieb

    systemctl status jellyfin-dlna
    journalctl -u jellyfin-dlna -f
    sudo jellyfin-dlna check          # Konfiguration, Netzwerk, Anmeldung
    curl http://<IP-des-Pi>:8097/healthz

Der Dienst startet beim Booten und wartet selbst auf Netzwerk und Tunnel. Nach
einem Absturz startet systemd ihn nach 5 Sekunden neu, ohne je aufzugeben. Ein
Watchdog erkennt auch Hänger. Ändert sich die LAN-Adresse, meldet er sich neu an.

### Updates

    sudo jellyfin-dlna update             # neueste Version installieren
    jellyfin-dlna update -check           # nur nachsehen
    sudo jellyfin-dlna update -version v1.2.3

Der Timer `jellyfin-dlna-update.timer` erledigt das täglich gegen 4:30 Uhr und
verschiebt es, solange ein Stream läuft. Das neue Binary wird gegen
`SHA256SUMS` geprüft, probeweise gestartet und dann ausgetauscht. Läuft der
Dienst danach nicht 20 Sekunden stabil, kommt die vorige Version zurück und die
fehlerhafte wird künftig übersprungen. Abschalten:
`sudo systemctl disable --now jellyfin-dlna-update.timer`

Die Prüfsumme schützt vor defekten Downloads. Wer das GitHub-Konto
kontrolliert, kontrolliert auch die Updates: Bitte 2FA aktivieren.

### Firewall

| Port | Richtung | Zweck |
|---|---|---|
| UDP 1900 | eingehend, Multicast 239.255.255.250 | Suche (SSDP) |
| IGMP | eingehend vom Router | hält die Suche dauerhaft am Leben |
| TCP 8097 | eingehend aus dem LAN | Verzeichnis und Streams |

Am Router nichts freigeben, der Proxy gehört nur ins Heimnetz.

Ist `ufw` installiert, legt `install.sh` das Profil
`/etc/ufw/applications.d/jellyfin-dlna` mit beiden Ports an. Ist `ufw` aktiv,
bietet es an, den Zugriff aus dem Netz des LAN-Interfaces zu erlauben. Es schaltet
`ufw` nie selbst ein. Von Hand, hier für `192.168.178.x`:

    # einschalten
    sudo ufw allow from 192.168.178.0/24 to any app jellyfin-dlna
    sudo ufw allow from 192.168.178.0/24 to 224.0.0.0/4 proto igmp comment jellyfin-dlna
    # ausschalten
    sudo ufw delete allow from 192.168.178.0/24 to any app jellyfin-dlna
    sudo ufw delete allow from 192.168.178.0/24 to 224.0.0.0/4 proto igmp
    # prüfen
    sudo ufw status

Die IGMP-Regel ist wichtig: Der Router fragt regelmäßig nach, wer Suchanfragen
bekommen will. `ufw` verwirft diese Nachfragen sonst, und der Fernseher findet den
Server nach einigen Minuten nicht mehr. Der Proxy meldet sich zusätzlich alle
2 Minuten von selbst neu an.

Nach einer Änderung von `http_port` oder einem Wechsel des Heimnetzes
`install.sh` noch einmal ausführen, dann passt es Profil und Freigabe an.

Der Proxy lauscht nur auf der LAN-IP und nimmt nur private Adressen an. Eine
Anmeldung kennt DLNA nicht: Jedes Gerät im LAN kann die Filme sehen.

### Docker (optional)

SSDP braucht Multicast, deshalb nur mit **Host-Netzwerk**. Die Konfiguration
muss für UID 65534 lesbar sein. `update` gilt hier nicht, stattdessen das
Image neu bauen.

    docker build -t jellyfin-dlna .
    docker run -d --name jellyfin-dlna --network host --restart always \
      -v /etc/jellyfin-dlna/config.json:/etc/jellyfin-dlna/config.json:ro \
      -v jellyfin-dlna:/var/lib/jellyfin-dlna jellyfin-dlna

## Test mit VLC

1. PC im selben LAN: VLC öffnen, *Ansicht > Wiedergabeliste*, links
   *Lokales Netzwerk > Universal Plug'n'Play*.
2. „Jellyfin“ erscheint nach einigen Sekunden. Bibliothek öffnen, Film starten.
3. Im Film springen. Das muss bei Originalen gehen (Adresse endet auf
   `direct.…`), bei Transcodes nicht.
4. Wiederaufnahme prüfen: Tunnel während des Films kurz trennen. Nach
   dem Verbinden läuft der Film weiter, im Log steht `Stream fortgesetzt`.

## Fehlersuche

| Symptom | Ursache und Abhilfe |
|---|---|
| Fernseher findet den Server nicht | `sudo jellyfin-dlna check`. Stimmt `interface`? Gleiches Netz, kein Gast-WLAN, Firewall offen? Am Router „IGMP Snooping“ oder „AP-Isolation“ abschalten. Fernseher ganz aus- und einschalten. |
| Server wird nur kurz nach dem Start gefunden | Firewall verwirft IGMP: `install.sh` noch einmal ausführen |
| Server da, aber Fehler beim Öffnen | Jellyfin nicht erreichbar: `/healthz` zeigt `unreachable`. Tunnel prüfen. |
| `login_failed` | Zugangsdaten falsch. Der Proxy versucht es erst nach 5 Minuten erneut, weil Jellyfin Konten nach wenigen Fehlversuchen sperrt. Nach der Korrektur den Dienst neu starten. |
| Film startet nicht, Format nicht unterstützt | Codec aus `allowed_…` entfernen oder `mode` auf `transcode` stellen |
| Film ruckelt ständig | `sudo jellyfin-dlna set max_bitrate_kbps 6000` (Leitung zu langsam) |
| Film hakt nur ab und zu | `sudo jellyfin-dlna set buffer_mb 64` (Aussetzer überbrücken) |
| Kein Ton | Tonformat (oft DTS) aus `allowed_audio_codecs` entfernen, ggf. `ac3` als Ziel |
| Spulen geht nicht | Es ist ein Transcode, siehe oben |
| Neue Filme fehlen | bis zu `cache_ttl` warten, manche Fernseher puffern selbst |
| `address already in use` | `http_port` ändern |

Für genaue Analysen `log_level` auf `debug` stellen. Dann stehen alle Anfragen
des Fernsehers samt User-Agent und Headern im Log, Zugangsdaten nie.

SD-Karte: Der Dienst schreibt nur die UUID. Wer auch das Journal im RAM halten
will, setzt `Storage=volatile` in `/etc/systemd/journald.conf`.

## Entwicklung

    go vet ./...
    go test -race ./...               # benötigt gcc
    GOARCH=386 go test ./...          # 32 Bit
    ./build.sh v1.2.3                 # alle Binaries nach dist/

### Neue Version veröffentlichen

    make release

Das Skript prüft, ob alles committet und hochgeladen ist und ob die Tests auf
GitHub bestanden sind. Dann zeigt es die Änderungen, fragt nach der Art der
Version und veröffentlicht erst nach ausdrücklicher Bestätigung. GitHub Actions
testet, baut und stellt das Release bereit, aus dem sich auch die Selbst-Updates
bedienen. Nötig sind nur `git`, `curl` und `make`, kein Go. `make status` zeigt
den aktuellen Stand, `make` alle Befehle.

| Paket | Aufgabe |
|---|---|
| `cmd/jellyfin-dlna` | Befehle, Dienstablauf |
| `internal/ssdp` | Bekanntmachung im LAN |
| `internal/upnp` | Gerätebeschreibung, SOAP, DIDL-Lite |
| `internal/server` | HTTP-Endpunkte |
| `internal/library` | Verzeichnisbaum und Cache |
| `internal/jellyfin` | Jellyfin-API |
| `internal/stream` | Streams, Wiederaufnahme, Wahl des Formats |
| `internal/update` | Selbst-Update |

**Abhängigkeiten:** keine außer der Go-Standardbibliothek. Deshalb ist die
Konfiguration JSON statt YAML.

**Jellyfin-Versionen:** Endpunkte gegen die OpenAPI-Beschreibungen von 10.10.7,
10.11.0 und 12.4 geprüft. `DELETE /Videos/ActiveEncodings` fehlt in der
Beschreibung von 12.4, ist im Quellcode aber vorhanden. Als Rückfall dient
`POST /Sessions/Playing/Stopped` ohne `ItemId`, damit nichts als gesehen gilt.

### Teststand

Siehe [TESTS.md](TESTS.md): was ausgeführt wurde und was noch offen ist.

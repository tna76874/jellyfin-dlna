# Teststand

## Ausgeführt

| Test | Umgebung |
|---|---|
| `go vet ./...`, `go test -race ./...` | linux/amd64 |
| `go test ./...` mit 32 Bit, einschließlich simulierter Datei über 4 GB | GOARCH=386 |
| dasselbe als ARMv6 | QEMU |
| Hash-Vergleich nach Abbrüchen, Stillstand und abgelaufenem Token | Fake-Jellyfin |
| Token, Zugangsdaten und Jellyfin-Adresse nie in Antworten, Geheimnisse nie im Log | Fake-Jellyfin |
| Bau aller vier Binaries | linux/amd64 |
| Echtes Binary: Start ohne Jellyfin, 3000 Filme, zwei Streams über einen Serverneustart hinweg, SIGTERM. Spitze 32 MB RAM (vor Einbau des Puffers) | linux/amd64, Fake-Jellyfin |
| SSDP: Ankündigung, Suche und Abmeldung per Multicast | Container-Netz |
| Echtes Binary gegen **echten Jellyfin 12.4**: Anmeldung, Filme, Serien, Cover, Original und Ausschnitt bytegleich, 416, Transcode AVI nach MPEG-TS (H.264, AAC), ffmpeg endet beim Trennen | linux/amd64 |
| Puffer (32 MB je Stream): zwei Streams mit 10 Mbit/s, Server 15 s weg, TV erhält durchgehend Daten. Spitze 77 MB RAM | linux/amd64, Fake-Jellyfin |
| Echter Jellyfin 12.4 mitten im Film abgeschossen und neu gestartet: empfangene Datei bytegleich | linux/amd64 |
| CI auf GitHub (erster Commit, ohne Puffer): Race, 386, ARMv6, Lint, vier Binaries, Docker-Image | GitHub Actions |
| `make release` mit allen Fehlerfällen | lokales Test-Repository, simulierte GitHub-API |
| `install.sh` mit v1.0.0: Neuinstallation, lassen, anpassen, zurücksetzen, Abbruch, beschädigte Datei, ohne Terminal, anderer Port, anderes Netz, Deinstallation | isolierter Namespace, echtes `ufw` 0.36.2, `systemctl` simuliert |
| Installation auf echtem ARM-Gerät (arm64, systemd, `ufw`) mit Jellyfin 12.4; Verzeichnis, Original und DLNA-Suche vom Laptop im WLAN aus | Heimnetz mit FRITZ!Box |
| Firewall-Freigabe samt IGMP: neu, ergänzen, Netzwechsel, Deinstallation; regelmäßige Multicast-Neuanmeldung als IGMP-Paket mitgeschnitten (Intervall auf 6 s verkürzt) | isolierter Namespace, echtes `ufw` 0.36.2 |

## Offen (nicht ausgeführt)

- echter Fernseher, Wiedergabe in VLC
- Selbst-Update gegen ein echtes GitHub-Release, einschließlich Rücknahme
- Docker-Image im Dauerbetrieb (gebaut und gestartet wurde es in der CI)

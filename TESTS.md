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
| Echtes Binary: Start ohne Jellyfin, 3000 Filme, zwei Streams über einen Serverneustart hinweg, SIGTERM. Spitze 32 MB RAM | linux/amd64, Fake-Jellyfin |
| SSDP: Ankündigung, Suche und Abmeldung per Multicast | Container-Netz |

## Offen (nicht ausgeführt)

- echter Raspberry Pi, echter Fernseher, VLC
- `install.sh` und die systemd-Units auf einem laufenden System
- Selbst-Update gegen ein echtes GitHub-Release, einschließlich Rücknahme
- Docker-Image (wird in der CI gebaut)
- arm64-Binary (nur gebaut)

.DEFAULT_GOAL := help
.PHONY: help release status test build

help: ## Diese Übersicht
	@echo "jellyfin-dlna"
	@echo
	@grep -E '^[a-z]+:.*##' $(MAKEFILE_LIST) | sed 's/:.*## /|/' | awk -F'|' '{ printf "  make %-9s %s\n", $$1, $$2 }'

release: ## Neue Version veröffentlichen (führt Schritt für Schritt)
	@./scripts/release.sh

status: ## Aktuelle Version, offene Änderungen und CI anzeigen
	@./scripts/release.sh --status

test: ## Alle Tests ausführen (benötigt Go)
	go vet ./...
	go test ./...

build: ## Alle Binaries nach dist/ bauen (benötigt Go)
	./build.sh "$$(git describe --tags --always --dirty)"

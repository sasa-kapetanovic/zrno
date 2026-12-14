PI    ?= pi
BIN   := build/pocketops-dashboard
STAGE := /tmp/pocketops-deploy

.PHONY: build run-local deploy logs test test-pg

# Cross-compile for Pi Zero W (ARMv6, 32-bit), fully static.
build:
	cd dashboard && CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 \
		go build -trimpath -ldflags="-s -w" -o ../$(BIN) .
	@ls -lh $(BIN) | awk '{print "built", $$NF, $$5}'

test:
	cd dashboard && go vet ./... && go test ./...

# Same tests, plus every storage test against a real PostgreSQL in a
# throwaway Docker container (localhost only, removed afterwards).
PG_PORT ?= 55432
test-pg:
	@docker rm -f zrno-pg-test >/dev/null 2>&1 || true
	docker run -d --rm --name zrno-pg-test -e POSTGRES_PASSWORD=zrno-test \
		-p 127.0.0.1:$(PG_PORT):5432 postgres:17-alpine >/dev/null
	@until docker exec zrno-pg-test pg_isready -q -U postgres -h 127.0.0.1; do sleep 0.5; done
	cd dashboard && ZRNO_PG_DSN='postgres://postgres:zrno-test@127.0.0.1:$(PG_PORT)/postgres?sslmode=disable' \
		go test -count=1 -v -run 'Portable|SaveScan' ./... ; s=$$?; docker rm -f zrno-pg-test >/dev/null; exit $$s

# Run on the laptop for UI work: http://localhost:8080
run-local:
	cd dashboard && go run . -no-auth -addr 127.0.0.1:8080 -db ../build/zrno-local.db \
		-iface $$(ip route show default | awk '{print $$5; exit}')

# Build, copy to the Pi and (re)start services.
# First time: make deploy DASH_PSK='password'
deploy: build
	ssh $(PI) 'mkdir -p $(STAGE)'
	scp -q $(BIN) systemd/pocketops-dashboard.service scripts/wifi-fallback.sh \
		scripts/install-dashboard.sh polkit/50-zrno.rules $(PI):$(STAGE)/
	ssh $(PI) "cd $(STAGE) && sudo DASH_PSK='$(DASH_PSK)' bash install-dashboard.sh"

logs:
	ssh $(PI) 'journalctl -u pocketops-dashboard -u pocketops-wifi -n 40 --no-pager'

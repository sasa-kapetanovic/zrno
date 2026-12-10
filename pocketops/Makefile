PI    ?= pi
BIN   := build/pocketops-dashboard
STAGE := /tmp/pocketops-deploy

.PHONY: build run-local deploy logs

# Cross-compile for Pi Zero W (ARMv6, 32-bit), fully static.
build:
	cd dashboard && CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 \
		go build -trimpath -ldflags="-s -w" -o ../$(BIN) .
	@ls -lh $(BIN) | awk '{print "built", $$NF, $$5}'

# Run on the laptop for UI work: http://localhost:8080
run-local:
	cd dashboard && go run . -no-auth -addr 127.0.0.1:8080 -db ../build/zrno-local.db \
		-iface $$(ip route show default | awk '{print $$5; exit}')

# Build, copy to the Pi and (re)start services.
# First time: make deploy DASH_PSK='password'
deploy: build
	ssh $(PI) 'mkdir -p $(STAGE)'
	scp -q $(BIN) systemd/pocketops-dashboard.service scripts/wifi-fallback.sh \
		scripts/install-dashboard.sh $(PI):$(STAGE)/
	ssh $(PI) "cd $(STAGE) && sudo DASH_PSK='$(DASH_PSK)' bash install-dashboard.sh"

logs:
	ssh $(PI) 'journalctl -u pocketops-dashboard -u pocketops-wifi -n 40 --no-pager'

# SSH-Ziel des Pi, z. B. make deploy PI=cmon@192.168.1.10
PI ?= pi

.PHONY: run build build-pi test check deploy

run:
	mkdir -p testdateien
	go run ./cmd/homecloud -config config.dev.toml

build:
	CGO_ENABLED=0 go build -o bin/homecloud ./cmd/homecloud

build-pi:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o bin/pi/homecloud ./cmd/homecloud

test:
	go test ./...

check: test
	go vet ./...
	@test -z "$$(gofmt -l .)" || { echo "Nicht formatiert:"; gofmt -l .; exit 1; }

deploy: check build-pi
	ssh $(PI) 'mkdir -p ~/.homecloud-deploy'
	scp bin/pi/homecloud deploy/homecloud.service deploy/config.example.toml deploy/install.sh $(PI):.homecloud-deploy/
	ssh -t $(PI) 'sudo ~/.homecloud-deploy/install.sh'

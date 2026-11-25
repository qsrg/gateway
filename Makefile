.PHONY: build frontend test run e2e bench docker fmt test-consumer

fmt:
	gofmt -w .

build: frontend
	go build -o bin/gateway .
	go build -o bin/demo-upstream ./cmd/demo-upstream
	go build -o bin/demo-api-upstream ./cmd/demo-api-upstream

frontend:
	cd frontend && npm install && npm run build

test:
	go test ./...
	cd pkg/apireg && go test ./...

test-consumer:
	bash scripts/test-consumer.sh

run: build
	./bin/gateway -f etc/gateway.yaml

e2e:
	bash scripts/e2e.sh

bench:
	bash scripts/bench.sh

docker:
	docker build -t gateway:latest .

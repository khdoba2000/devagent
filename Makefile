.PHONY: build test vet run
build:
	go build -o bin/devagent ./cmd/devagent
test:
	go test -count=1 ./...
vet:
	gofmt -l . | (! grep .) && go vet ./...
run: build
	caffeinate -i ./bin/devagent

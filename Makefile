.PHONY: export stats dry-run sample-export test

export:
	go run . --export $(ARGS)

stats:
	go run . --stats $(ARGS)

dry-run:
	go run . --dry-run $(ARGS)

sample-export:
	go run . --sample-export $(ARGS)

test:
	go test ./...

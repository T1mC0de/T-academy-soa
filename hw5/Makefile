.PHONY: test

test:
	docker compose up --build -d
	docker compose --profile test run --rm integration-test

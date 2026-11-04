.PHONY: generate

generate:
	protoc -I api --go_out=. --go_opt=module=flightbooking --go-grpc_out=. --go-grpc_opt=module=flightbooking api/flight.proto

FROM golang:1.25-alpine AS build
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG SERVICE
RUN CGO_ENABLED=0 go build -o /service ./cmd/${SERVICE}

FROM alpine:3.22
WORKDIR /app
COPY --from=build /service /app/service
COPY migrations /app/migrations
EXPOSE 8080 50051
ENTRYPOINT ["/app/service"]

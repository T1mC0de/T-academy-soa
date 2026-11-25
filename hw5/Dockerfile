FROM golang:1.23-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /producer ./cmd/producer && CGO_ENABLED=0 go build -o /aggregator ./cmd/aggregator

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /producer /producer
COPY --from=build /aggregator /aggregator
COPY schema/movie_event.avsc /schema/movie_event.avsc
EXPOSE 8000
CMD ["/producer"]

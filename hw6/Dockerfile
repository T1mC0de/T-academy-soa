FROM golang:1.23-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
RUN CGO_ENABLED=0 go build -o /warehouse ./cmd/warehouse

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /warehouse /warehouse
COPY schemas schemas
COPY migrations migrations
EXPOSE 8000
ENTRYPOINT ["/warehouse"]

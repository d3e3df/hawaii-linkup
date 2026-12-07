FROM golang:1.25.0-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /bin/linkup ./cmd/linkup \
    && CGO_ENABLED=0 go build -trimpath -o /bin/migrate ./cmd/migrate \
    && CGO_ENABLED=0 go build -trimpath -o /bin/profileapi ./cmd/profileapi \
    && CGO_ENABLED=0 go build -trimpath -o /bin/ranking ./cmd/ranking

FROM alpine:3.22.1 AS backend
COPY --from=builder /bin/linkup /bin/migrate /bin/profileapi /usr/local/bin/
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/linkup"]

FROM alpine:3.22.1 AS ranking
COPY --from=builder /bin/ranking /usr/local/bin/
USER 65532:65532
EXPOSE 9090
ENTRYPOINT ["/usr/local/bin/ranking"]

FROM docker.io/library/golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /cave ./cmd/cave

FROM docker.io/library/alpine:3.23
RUN apk add --no-cache ca-certificates
COPY --from=build /cave /usr/local/bin/cave
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/cave"]

# syntax=docker/dockerfile:1

ARG VERSION=dev

FROM golang:1.25-alpine AS build
ARG VERSION
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/tplink-mcp .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/tplink-mcp /usr/local/bin/tplink-mcp
EXPOSE 8765
ENTRYPOINT ["/usr/local/bin/tplink-mcp"]
CMD ["--http", "0.0.0.0:8765"]

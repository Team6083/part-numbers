# The default must match the Go version in go.mod; CI passes it explicitly.
ARG GO_VERSION=1.26.12

FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG COMMIT=unknown
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
    -o /out/part-numbers ./cmd/part-numbers

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/part-numbers /part-numbers
USER 65532:65532
EXPOSE 8080 9090
ENTRYPOINT ["/part-numbers"]

# golang:1.25.9 -> sha256:8a7adc288b77e9b787cd2695029eb54d10ae80571a21d44fed68d067ad0a9c96
# alpine:3.24.1 -> sha256:28bd5fe8b56d1bd048e5babf5b10710ebe0bae67db86916198a6eec434943f8b
# distroless:nonroot -> sha256:963fa6c544fe5ce420f1f54fb88b6fb01479f054c8056d0f74cc2c6000df5240
FROM golang:1.25.9@sha256:8a7adc288b77e9b787cd2695029eb54d10ae80571a21d44fed68d067ad0a9c96 AS operator-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/manager ./cmd

FROM golang:1.25.9@sha256:8a7adc288b77e9b787cd2695029eb54d10ae80571a21d44fed68d067ad0a9c96 AS csi-build
WORKDIR /src
COPY third_party/k8s-csi-s3/ ./k8s-csi-s3/
COPY third_party/geesefs/   ./geesefs/
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/s3driver  ./k8s-csi-s3/cmd/s3driver
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/geesefs   ./geesefs

FROM alpine:3.24.1@sha256:28bd5fe8b56d1bd048e5babf5b10710ebe0bae67db86916198a6eec434943f8b AS csi
RUN apk add --no-cache ca-certificates fuse && rm -rf /var/cache/apk/*
COPY --from=csi-build /out/s3driver /usr/bin/s3driver
COPY --from=csi-build /out/geesefs  /usr/bin/geesefs
ENTRYPOINT ["/usr/bin/s3driver"]

FROM gcr.io/distroless/static:nonroot@sha256:963fa6c544fe5ce420f1f54fb88b6fb01479f054c8056d0f74cc2c6000df5240 AS operator
COPY --from=operator-build /out/manager /manager
USER 65532:65532
ENTRYPOINT ["/manager"]

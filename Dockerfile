# golang:1.26.12 -> sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f
# alpine:3.24.3 -> sha256:be2656061b536c1883c4034790e21d0a09c5aaaf51968b89368a3c0371ea2c9a
# distroless:nonroot -> sha256:18f4cc26c9ffa7f20a359298be7deadac5c607c8e03a02b8119f1a5fc2f82c99
FROM golang:1.26.12@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS operator-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/manager ./cmd

FROM golang:1.26.12@sha256:5f240956f965ebed294243ca174e775f8357e25d3a7bce8923d69c0909b08f7f AS csi-build
WORKDIR /src
COPY third_party/k8s-csi-s3/ ./k8s-csi-s3/
COPY third_party/geesefs/   ./geesefs/
RUN CGO_ENABLED=0 GOOS=linux go build -C k8s-csi-s3 -trimpath -ldflags="-s -w" -o /out/s3driver ./cmd/s3driver
RUN CGO_ENABLED=0 GOOS=linux go build -C geesefs    -trimpath -ldflags="-s -w" -o /out/geesefs  .

FROM alpine:3.24.3@sha256:be2656061b536c1883c4034790e21d0a09c5aaaf51968b89368a3c0371ea2c9a AS csi
# ponytail: apk upgrade patches alpine CVEs while the base image pin lags; drop once the alpine pin is bumped to a patched build
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates fuse && rm -rf /var/cache/apk/*
COPY --from=csi-build /out/s3driver /usr/bin/s3driver
COPY --from=csi-build /out/geesefs  /usr/bin/geesefs
ENTRYPOINT ["/usr/bin/s3driver"]

FROM gcr.io/distroless/static:nonroot@sha256:18f4cc26c9ffa7f20a359298be7deadac5c607c8e03a02b8119f1a5fc2f82c99 AS operator
COPY --from=operator-build /out/manager /manager
USER 65532:65532
ENTRYPOINT ["/manager"]

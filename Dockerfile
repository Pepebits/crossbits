FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/crossbits ./cmd/crossbits
RUN mkdir /out/data

# Only the program and the certificates it needs for HTTPS: no shell and no package manager.
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/crossbits /usr/local/bin/crossbits
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
VOLUME /data
EXPOSE 8790 8791
HEALTHCHECK --interval=2m --timeout=10s --start-period=30s CMD ["crossbits", "healthcheck"]
ENTRYPOINT ["crossbits"]
CMD ["serve"]

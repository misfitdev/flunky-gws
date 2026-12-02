FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build-env
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS
ARG TARGETARCH

FROM build-env AS build
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/floci-gws ./cmd/floci-gws
RUN mkdir -p /out/state

FROM build-env AS smoke-build
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/standalone-smoke ./cmd/standalone-smoke

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS smoke
COPY --from=smoke-build /out/standalone-smoke /standalone-smoke
USER 65532:65532
ENTRYPOINT ["/standalone-smoke"]

FROM build-env AS e2e-build
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags='-s -w' -o /out/workspace-e2e ./cmd/workspace-e2e
RUN mkdir -p /out/evidence

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS e2e
COPY --from=e2e-build /out/workspace-e2e /workspace-e2e
COPY --chown=65532:65532 --from=e2e-build /out/evidence /evidence
USER 65532:65532
ENTRYPOINT ["/workspace-e2e"]

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS runtime
COPY --from=build /out/floci-gws /floci-gws
COPY --chown=65532:65532 --from=build /out/state /state
USER 65532:65532
EXPOSE 4590
HEALTHCHECK --interval=10s --timeout=3s --start-period=5s CMD ["/floci-gws", "--healthcheck"]
ENTRYPOINT ["/floci-gws"]

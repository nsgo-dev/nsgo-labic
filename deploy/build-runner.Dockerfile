# The machine of one NSGo Cloud build: Go, nsgo, packaging tools and the runner.
# Build it from the repository root:
#   docker build -f deploy/build-runner.Dockerfile -t labic-build-runner .
FROM golang:1.27.5-bookworm AS runner
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /labic-build-runner ./cmd/build-runner

FROM golang:1.27.5-bookworm
ARG NSGO_VERSION=0.7.0
ARG TARGETARCH
RUN apt-get update \
    && apt-get install -y --no-install-recommends nsis \
    && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) sum=742f0c23adaa476594c658001421249676b781d16a713bb407defbfd4d6fa31c ;; \
      arm64) sum=cb4f5f346034b6c48744436deb92748924f64f935bca143e19c93b7b757f66b2 ;; \
      *) echo "unsupported architecture $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/nsgo.tar.gz "https://github.com/nsgo-dev/nsgo/releases/download/v${NSGO_VERSION}/nsgo_${NSGO_VERSION}_linux_${TARGETARCH}.tar.gz"; \
    echo "$sum  /tmp/nsgo.tar.gz" | sha256sum -c -; \
    mkdir /tmp/nsgo; tar -xzf /tmp/nsgo.tar.gz -C /tmp/nsgo; \
    install -m 0755 "$(find /tmp/nsgo -type f -name nsgo)" /usr/local/bin/nsgo; \
    rm -rf /tmp/nsgo /tmp/nsgo.tar.gz
COPY --from=runner /labic-build-runner /usr/local/bin/labic-build-runner
RUN useradd --create-home builder
USER builder
# A read-only module cache would stop the runner from deleting its workspace.
ENV GOFLAGS=-modcacherw
ENTRYPOINT ["/usr/local/bin/labic-build-runner"]

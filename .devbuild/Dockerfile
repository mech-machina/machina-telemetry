# dev-image go 1.26.9-buf-py314-adoc images/Dockerfile.go
# Raise Go with the projects' go.mod, and golangci-lint with the workstation's.
FROM golangci/golangci-lint:v2.14.0 AS lint

# The shipped skill scripts need python 3.14; Debian's is 3.11.
FROM python:3.14-slim-bookworm AS py

FROM golang:1.26.9-bookworm

# Port 80 is blocked by the namespace's NetworkPolicy.
RUN sed -i 's,http://,https://,g' /etc/apt/sources.list.d/debian.sources \
    && apt-get update \
    && apt-get install -y --no-install-recommends findutils gcc git jq make rsync ruby libffi8 libsqlite3-0 libssl3 \
    && rm -rf /var/lib/apt/lists/*
# The rendered docs/TESTS.html is committed: the controller machine's asciidoctor, not Debian's.
RUN gem install --no-document asciidoctor -v 2.0.26 && asciidoctor --version
COPY --from=py /usr/local/bin/ /usr/local/bin/
COPY --from=py /usr/local/lib/ /usr/local/lib/
RUN ldconfig && python3 -c 'import sys, ctypes, sqlite3, ssl, lzma, bz2, zlib; sys.exit(sys.version_info < (3, 14))'
# For the Python tests of repositories that use this pool.
RUN python3 -m pip install --no-cache-dir 'pytest==9.*' && python3 -m pytest --version
COPY --from=lint /usr/bin/golangci-lint /usr/local/bin/golangci-lint
RUN go version && golangci-lint version
# Code generators for protobuf / Connect repositories.
RUN GOBIN=/usr/local/bin go install github.com/bufbuild/buf/cmd/buf@latest \
    && GOBIN=/usr/local/bin go install google.golang.org/protobuf/cmd/protoc-gen-go@latest \
    && GOBIN=/usr/local/bin go install connectrpc.com/connect/cmd/protoc-gen-connect-go@latest \
    && rm -rf /go/pkg /root/.cache \
    && buf --version && protoc-gen-go --version && protoc-gen-connect-go --version
# golangci-lint refuses a module whose go version is newer than the Go it was built with: fail the image build,
# not a later lint run, when the two drift apart.
RUN set -e; \
    l=$(golangci-lint version 2>&1 | sed -n 's/.*built with go\([0-9]*\.[0-9]*\).*/\1/p'); \
    g=$(go env GOVERSION | sed 's/^go\([0-9]*\.[0-9]*\).*/\1/'); \
    if [ -z "$l" ]; then echo "warning: cannot read golangci-lint's Go version"; \
    elif [ "$(printf '%s\n%s\n' "$l" "$g" | sort -V | head -1)" != "$g" ]; then \
      echo "golangci-lint is built with go$l, older than the image's go$g: raise golangci-lint"; exit 1; fi

# The image's /go dies with the container; /work keeps the module cache. A newer go.mod fetches its toolchain.
ENV GOPATH=/work/go GOTOOLCHAIN=auto
ENV PATH=/work/go/bin:$PATH

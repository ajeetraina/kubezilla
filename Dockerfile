# --- build ---
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=v0.1.0-dev
RUN CGO_ENABLED=0 go build \
      -ldflags "-s -w -X github.com/ajeetraina/kubezilla/internal/version.Version=${VERSION}" \
      -o /out/kubezilla ./cmd/kubezilla

# --- runtime (distroless, nonroot) ---
FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/kubezilla /usr/local/bin/kubezilla
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/kubezilla"]
CMD ["--help"]

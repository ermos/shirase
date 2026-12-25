# Both build stages run natively and cross-compile, so arm64 images need no emulation.
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /src
RUN npm install -g pnpm@10
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS server
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/dist web/dist
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /shirase .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=server /shirase /shirase
EXPOSE 8080
ENTRYPOINT ["/shirase"]

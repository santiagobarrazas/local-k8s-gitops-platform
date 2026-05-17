FROM golang:1.22-alpine AS build
WORKDIR /src
COPY shared ./shared
COPY mcp-server ./mcp-server
WORKDIR /src/mcp-server
RUN go mod download
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/mcp-server ./cmd/api

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/mcp-server /mcp-server
EXPOSE 8085
USER nonroot:nonroot
ENTRYPOINT ["/mcp-server"]

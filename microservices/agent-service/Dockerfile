FROM golang:1.22-alpine AS build
WORKDIR /src
COPY shared ./shared
COPY agent-service ./agent-service
WORKDIR /src/agent-service
RUN go mod download
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/agent-service ./cmd/api

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/agent-service /agent-service
EXPOSE 8084
USER nonroot:nonroot
ENTRYPOINT ["/agent-service"]

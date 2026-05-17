FROM golang:1.22-alpine AS build
WORKDIR /src
COPY shared ./shared
COPY auth-service ./auth-service
WORKDIR /src/auth-service
RUN go mod download
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/auth-service ./cmd/api

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/auth-service /auth-service
EXPOSE 8081
USER nonroot:nonroot
ENTRYPOINT ["/auth-service"]

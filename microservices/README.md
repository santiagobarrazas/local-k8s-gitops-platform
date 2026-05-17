# Local Kubernetes GitOps Ticket Platform

Microservice scaffold for a ticket platform with Go services, a React frontend, PostgreSQL, Redis, RabbitMQ, Qdrant, and an MCP gateway for agent tools.

## Services

- `auth-service`: registration, login, JWT issuance, and current-user identity.
- `user-service`: team member profile APIs.
- `ticket-service`: ticket CRUD, workflow transitions, effort, priority, assignment, permission-aware cache invalidation, and ticket events.
- `agent-service`: indexes tickets into Qdrant and answers natural-language questions through vector search.
- `mcp-server`: exposes permission-aware tools that call the backend using the requesting user's bearer token.
- `frontend`: React UI for board, tickets, team, and agent search.

## Infrastructure

`docker-compose.yml` starts:

- PostgreSQL on `localhost:5432`
- Redis on `localhost:6379`
- RabbitMQ management on `localhost:15672`
- Qdrant on `localhost:6333`
- all backend services and the frontend

## Local Run

```bash
cd microservices
cp .env.example .env
docker compose up --build
```

Frontend: `http://localhost:5173`

Go workspace checks:

```bash
go test ./shared/... ./auth-service/... ./user-service/... ./ticket-service/... ./agent-service/... ./mcp-server/...
```

Service ports:

- auth: `8081`
- users: `8082`
- tickets: `8083`
- agent: `8084`
- mcp: `8085`

## Caching Criteria

Redis is used only for read models that are safe to recompute:

- ticket detail responses, keyed by ticket id plus requesting user/role
- ticket lists, keyed by team, role, status, and query filters

Writes and workflow transitions invalidate matching ticket detail keys and team list keys. The services do not cache authorization decisions, login responses, or mutable command responses.

## Queue Criteria

RabbitMQ is used for asynchronous side effects that do not need to block the user's request:

- ticket created/updated/transitioned events
- embedding/indexing work for Qdrant
- future notifications, audit projections, and automation hooks

The request path persists the source-of-truth state in PostgreSQL first, then publishes a best-effort event. A production hardening pass should add a transactional outbox.

## Agent and MCP Boundary

Qdrant is owned by `agent-service`. The MCP server does not query Qdrant directly because that would bypass the domain APIs and make permission handling fragile. Instead, MCP tools forward the user's bearer token to backend APIs. The ticket service remains the source of truth for whether a user can see or mutate a ticket.

`agent-service` uses Gemini embeddings when `GEMINI_API_KEY` is set. It calls Google's official Gemini embedding endpoint with `gemini-embedding-001` and requests a fixed 64-dimensional output so the local Qdrant collection remains lightweight. Without a key, the service falls back to a deterministic local embedder for development.

The agent chat uses `GEMINI_AGENT_MODEL` (`gemini-2.5-flash` by default) as the reasoning model. Ticket RAG is one tool, backend actions are exposed through the MCP server, and web research runs through Gemini Google Search grounding so answers can include public-source citations.

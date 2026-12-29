# Working on HEL

Keep reasoning and replies brief. Make a quick check for an obvious fix. If you're still blocked or need a decision, ask the project owner one focused question right away. Avoid speculative work and repeated retries.

Read the [README](README.md) for the project structure, setup and test commands. Route REST, MCP, and A2A requests through the same task service so every entry point enforces the same permissions and state transitions.

## Project skills

Read the relevant skills before making changes. For work spanning both agent protocols, read both protocol guides.

- [Go](.agents/skills/go/SKILL.md) covers idiomatic implementation and testing. [Upstream revision](https://github.com/spf13/go-skills/tree/050ab39662451d0bba93f9ee01cee163b610e45d/go)
- [PostgreSQL](.agents/skills/postgres-pro/SKILL.md) covers queries, indexes, JSONB and maintenance. HEL uses standalone PostgreSQL with pgx. [Upstream revision](https://github.com/Jeffallan/claude-skills/tree/2a775921812cc1621a104c29adc2a72d0d243b9d/plugin/skills/postgres-pro)
- [Docker](.agents/skills/docker-project-foundations/SKILL.md) covers Dockerfiles, build context and local Compose setup. [Upstream revision](https://github.com/docker/skills/tree/80c327c9d2303393b0604aa04a61bfe84bb0e739/skills/docker-project-foundations)
- [Model Context Protocol (MCP) server development](.agents/skills/build-mcp-server/SKILL.md) covers tool design, transport, and authentication. Adapt the examples to Go using the [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk).
- [Agent2Agent (A2A) CLI](.agents/skills/a2a-cli/SKILL.md) covers agent discovery, task submission, and status checks. Run `a2a version` to verify the CLI is available before testing. For server implementation, consult the [A2A Go SDK](https://github.com/a2aproject/a2a-go).

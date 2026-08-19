# Diagram Conventions

All diagrams are **text sources** committed under [src/](src/) so they diff, review, and version like code. No binary images, no external diagram tools.

## Format

- **Mermaid** is the default. It renders in GitHub, most IDEs, and the docs themselves.
- **D2** is permitted for large system diagrams where Mermaid layout breaks down.
- Diagrams may be embedded inline in a document *and* kept in `src/` when reused across documents. Inline-only is fine for single-use diagrams.

## Naming

`NN-short-slug.mmd` — where `NN` is the owning document number. Example: `01-container-diagram.mmd`.

## C4 levels

| Level | Name | Used in | Shows |
|---|---|---|---|
| L1 | System Context | 01 | The platform, its users, and external systems. No internals. |
| L2 | Container | 01, 04 | Deployable units, datastores, and the protocols between them. |
| L3 | Component | Component documents | Internals of one container: ports, adapters, and their collaborations. |
| L4 | Code | — | Not produced. Code is the source of truth at this level. |

## Rules

- Every diagram has a caption stating what question it answers.
- Sequence diagrams **must** show at least one failure path, not only the happy path.
- No vendor names in diagrams that depict core contracts — use the port name (`VectorStore`, `LLMProvider`, `EventBus`).
- Prefer several focused diagrams over one exhaustive one. A diagram that needs a legend to be readable is too dense.

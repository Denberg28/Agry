# AGENTS.md — Agry

Aligned with shared baseline [Denberg28/Agents_md](https://github.com/Denberg28/Agents_md/blob/main/AGENTS.md) (v1.4, 17 November 2026).

## 1. Project Identity and Priorities

**Agry** is an offline-first Windows drive-thru Point-of-Sale (POS) and ordering platform built for agricultural products (produce, grains, poultry/eggs, bundles) operating on budget Windows PCs and laptops.

Prioritize **reliability, data integrity, offline resilience, inter-system interoperability, low hardware footprint, and maintainability**. Prefer free-first, zero-dependency runtime solutions.

Repository state and observed behavior are the source of truth. Never fabricate test results, Windows/hardware validation, or release readiness.

## 2. Architecture Boundaries

- **Single static binary (`agry.exe`)**: Pure Go (`CGO_ENABLED=0`) with embedded SQLite (`modernc.org/sqlite`) and embedded vanilla HTML/CSS/JS frontend (`web/embed.go`). Do not add Node.js build pipelines, Electron, or heavy runtime dependencies unless justified by a concrete requirement.
- **Exact arithmetic**: Store all money as `int64` minor units (`cents` / centavos) and all quantities/weights as `int64` milli-units (`qty_milli`, where `1000` = `1.000 kg` or `1 pc`). Never use floating-point math for totals, discounts, tax, or change.
- **Single-owner persistence**: All SQLite reads/writes live in `internal/store/`. Configure SQLite with `WAL`, `synchronous=FULL`, `foreign_keys=ON`, and `busy_timeout=5000`. Use transactions for all state transitions and append an audit record in the same transaction.
- **Explicit order lifecycle**: `QUEUED -> PACKING -> READY -> COMPLETED`, with controlled `CANCELLED` / `VOIDED` (mandatory reason). Optimistic concurrency (`version`) prevents silent overwrites across LAN stations.
- **Offline-first & safe networking**: Bind `127.0.0.1:8787` by default. Multi-station LAN mode (`0.0.0.0:8787`) is opt-in and supports an optional write PIN (`AGRY_LAN_PIN`). Never add external CDN scripts, online fonts, or telemetry.

## 3. Code Organization, Manual Edits, and Auditability

- Organize authored code into coherent, paragraph-like sections separated by blank lines, with searchable headings and concise plain-language comments explaining purpose, what to edit, and expected result (e.g., `UI — Theme colors`, `UI — Spacing`, `POS — Order state machine`, `Store — SQLite durability pragmas`).
- Keep one authoritative definition for each setting, state rule, and style token (`web/static/css/tokens.css`, `internal/config/config.go`, `internal/domain/state.go`).
- Update `docs/CODE_EDIT_GUIDE.md` whenever a common tunable setting or controlling section changes.
- Keep diffs focused on the requested outcome; separate optional refactors/formatting from functional changes.

## 4. Reproducible Setup, Checks, and QA Gates

- Required local commands:
  - `go vet ./...`
  - `go test -race ./...`
  - `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o dist/agry.exe ./cmd/agry`
- Required QA gates are defined in `docs/TESTING.md` (Gates A–F).
- Use **PASS**, **FAIL**, **NOT TESTED**, **BLOCKED**, or **N/A** (with reason) and label evidence level (**reviewed**, **build verified**, **simulator/browser tested**, **hardware tested**, **field validated**).
- Missing Windows workstation / printer / scale validation keeps releases at **test candidate / prerelease** until field checks pass.

## 5. Continuity and Project Memory

- Keep documentation proportional and current:
  - `README.md` — quickstart, install, upgrade, rollback, CLI flags
  - `docs/ARCHITECTURE.md` — spec, user flows, interfaces, failure/recovery, acceptance criteria
  - `docs/CODE_EDIT_GUIDE.md` — manual-edit locator table
  - `docs/TESTING.md` — QA gates, commands, regression suite, Windows HIL checklist, evidence log
  - `docs/KNOWN_ISSUES.md` — verified limitations and tracked defects
  - `CHANGELOG.md` — versioned release notes
- Never reuse published tags/versions or conceal regressions.

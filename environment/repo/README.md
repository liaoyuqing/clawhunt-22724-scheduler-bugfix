# schedd

`schedd` is a small workflow orchestration scheduler backed by PostgreSQL 16:
tasks form a DAG, workers claim task leases, failed attempts use exponential
backoff, and each tenant has a concurrency quota.

## Packages

- `lease` - task claims, lease tokens, side-effect records, terminal transitions
- `dag` - dependency readiness / skip propagation for workflow DAGs
- `retry` - exponential backoff policy
- `quota` - per-tenant concurrency slots
- `scheduler` - one scheduling tick: propagate DAG, claim, run handler, finalize
- `pgtest` - test helper creating an isolated PostgreSQL schema per test

## Running the tests

The suite needs a reachable PostgreSQL 16 with a user that may create schemas.
Connection settings come from `SCHEDD_TEST_DSN` (keyword/value string) or the
standard `PGHOST`/`PGPORT`/`PGUSER`/`PGPASSWORD`/`PGDATABASE`/`PGSSLMODE`
variables. The bundled compose stack provides all of them inside the app
containers; from the host, run `docker compose up -d db` and point
`SCHEDD_TEST_DSN` at the published loopback port (see task `README.md`).

```bash
go test -count=1 ./...              # whole suite
go test -count=1 ./tests/faults -v  # failing fault-reproduction tests
go vet ./...
gofmt -l .
```

On the unmodified baseline the package tests pass and the nine tests under
`tests/faults` fail. See `instruction.md` at the task root for the production
incident reports and the acceptance criteria.

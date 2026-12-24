# Mutation testing (gremlins v0.6.0)

## Gate on pull requests

`mutation-fast` (ci.yml) and `make mutation` loop over every package under `internal/domain/` (`./internal/domain/*/`),
one `gremlins unleash` each, `|| exit 1`, timeout 30 min, thresholds from `.gremlins.yaml` (plain numbers: efficacy 98,
mutant-coverage 94; gremlins fails at or below them). That already covers the only class-A domain package
(`checkoutsession`) and the class-B `shared` package, so wave 2 left ci.yml and the Makefile unchanged. The weekly
`mutation` job (scheduled.yml) runs `gremlins unleash ./internal/domain` (the `make mutation-full` target).

## Per package, before and after wave 2 (model-based tests)

Measured locally with a private GOCACHE after `go clean -testcache`, `gremlins unleash <pkg>` with `.gremlins.yaml`.

| Package | Before (develop f475dfa) | After | Gate |
| --- | --- | --- | --- |
| `internal/domain/checkoutsession` | 131 killed, 2 lived, 7 not covered: efficacy 98.50 %, mutator coverage 95.00 % | same: 131 / 2 / 7, 98.50 % / 95.00 % | passes (98 / 94) |
| `internal/domain/shared` | 31 killed: 100 % / 100 % | same: 100 % / 100 % | passes |

The packages were already saturated: every remaining mutant is listed below as equivalent or as a cover-profile
artefact, so the new model and oracle properties could not move the gremlins numbers. They add what gremlins does not
generate: 54 hand mutants (state, events, aliasing, zones, keys, policy boundaries; see PBT.md), all killed.

## Residual mutants

These mutants cannot be killed or covered by a test. They are not silenced in `.gremlins.yaml`; the
`checkoutsession` package carries them, which is why the gates sit at 98/94 and not at the fleet's 99/99.

| Package | File:line | Mutator | Status | Why |
| --- | --- | --- | --- | --- |
| checkoutsession | `transitions.go:142:31` (`backoff` loop `d < MaxBackoff`) | CONDITIONALS_BOUNDARY | LIVED, equivalent | `d` takes the values 30s, 1m, 2m, 4m, 8m, 16m (`firstBackoff` doubled), never exactly `MaxBackoff` (15m), so `<` and `<=` behave the same. |
| checkoutsession | `transitions.go:145:7` (`backoff` clamp `d > MaxBackoff`) | CONDITIONALS_BOUNDARY | LIVED, equivalent | When `d == MaxBackoff` the function returns `d`, which is `MaxBackoff`: `>` and `>=` return the same value. |
| checkoutsession | `session.go:57:19` (`OfferMargin = 2 * time.Minute`) | ARITHMETIC_BASE | NOT COVERED, artefact | A `const` initialiser is evaluated at compile time; the cover profile has no statement for it. |
| checkoutsession | `session.go:58:20` (`MaxBackoff = 15 * time.Minute`) | ARITHMETIC_BASE | NOT COVERED, artefact | Same. |
| checkoutsession | `session.go:59:20` (`firstBackoff = 30 * time.Second`) | ARITHMETIC_BASE | NOT COVERED, artefact | Same. |
| checkoutsession | `transitions.go:14:30` (`StuckAuthorizationAfter = 2 * time.Minute`) | ARITHMETIC_BASE | NOT COVERED, artefact | Same. |
| checkoutsession | `transitions.go:15:31` (`InDoubtAlertAfter = 20 * time.Hour`) | ARITHMETIC_BASE | NOT COVERED, artefact | Same. |
| checkoutsession | `transitions.go:16:31` (`InDoubtGiveUpAfter = 22 * time.Hour`) | ARITHMETIC_BASE | NOT COVERED, artefact | Same. |
| checkoutsession | `transitions.go:17:31` (`PurgePlacementAfter = 24 * time.Hour`) | ARITHMETIC_BASE | NOT COVERED, artefact | Same. |

`checkIdentity` (`open.go`) used a tagless `switch { case ...: }`, which the Go
cover tool does not instrument (2 NOT COVERED mutants); it is now an if-chain
with the same behaviour.

---
worth: later
where: app
added: 2026-10-27
---
# app test coverage is below 80%

Measured at 51cb3c5e with `go test -cover`: 69.1%. Most of the gap is `main.go` startup and wiring code:
`main`, `execute` (41%) and `makeDetector` (62%). The package fails the 80% threshold the commit checks
enforce.

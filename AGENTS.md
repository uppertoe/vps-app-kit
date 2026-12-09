# Working in vps-app-kit

This repository is Circuit, the component of Backbar that holds the behaviour
that every app shares. [How it fits together](https://github.com/uppertoe/vps-base-template/blob/main/design-docs/how-it-fits-together.md) shows where Circuit sits
among Backbar's other components.

The [Backbar charter](https://github.com/uppertoe/vps-base-template/blob/main/docs/charter.md) sets out the principles that every change keeps, and says which changes an agent decides alone, which need an independent review and which need the owner's approval.

## Build and test

Run these from the repository root. They are the same checks that `.github/workflows/ci.yml` runs.

```
test -z "$(gofmt -l .)"
go vet ./...
go vet -tags dev ./...
go vet -tags ownership_mutate ./...
go test -tags kittest -race -count=1 ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...
```

To run the checker that apps use against an app, run `go run ./cmd/kitlint all <path to the app>`.

The [README](README.md) is the manual, and its contents table lists each section.

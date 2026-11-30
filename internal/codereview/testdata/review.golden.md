# Code review

- Mode: standard (fake-provider)
- Base: `2222222222222222222222222222222222222222` (refs/heads/main)
- Head: `1111111111111111111111111111111111111111`
- Stages: generalist (strong-model), design (strong-model, cached)
- Instructions: `CLAUDE.md` (found)
- Dependencies (go): ok

## Defects

### F1 · P1 · Loop skips the first element

`sum.go:3-4` · logic · confidence 0.90 · generalist#1, design#2

**Trigger.** Sum([]int{1}) returns 0

**Evidence.** sum.go:3 `i := 1`

## Advisory

### F2 · P3 · [duplication] Re-implements slices.Max

`max.go:10-18` · design · confidence 0.60 · design#1

**Trigger.** Two copies drift

**Evidence.** stdlib slices.Max

## Dropped

- not_introduced: Old bug (`old.go:7`; generalist#2)

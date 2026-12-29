# Issue #134 — ASN list regeneration: new list is saved, prefixes stay old — TODO

https://github.com/JohnnyVBut/cascade/issues/134

**Status:** analysed 2026-12-29, not fixed (postponed).

## Symptom

After ASNs are appended to an existing ipset alias, they are shown in the alias
form, but the set still holds only the prefixes of the original ASNs.

## What was reproduced

In the edit form (Generate Now), on a test server, kernel mode:

| Entered | Prefixes | Field after reopening |
|---|---|---|
| `13335` | 1115 | `13335` |
| `13335,32934` | 1149 (address from the new network is in the set) | `13335,32934` |
| `13335,32934 15169` (space instead of comma) | 1149, unchanged | `13335,32934 15169` |

The normal path works. The symptom appears when generation fails: the error is
only a toast, and the form keeps the new list.

What made it fail for the author is unknown. A wrong separator and any RIPEstat
error both lead to the same state.

## Cause

- `aliases.Manager.StartGenerate` (`internal/aliases/manager.go`) saves
  `generatorOpts` before the generation job runs.
- `ipset.fetchASNList` (`internal/ipset/prefixes.go`) splits on commas only, and
  one failed ASN fails the whole job.

## Related

An ASN without announced prefixes (tried `4294967295`) is skipped silently and
the job reports success.

## TODO

- [ ] Save `generatorOpts` only after a successful generation.
- [ ] Accept spaces, semicolons and new lines as separators.
- [ ] Report the ASNs that returned no prefixes.
- [ ] Keep the last generation error visible in the alias form.

---
title: Shared resources
kind: rule
---

Intro text before any heading about the machine.

# Resources

## Heavy runs

Every test suite or build runs under the shared heavy lock, one at a time.
Wait for the lock; keep edits outside it.

## Disk

Clean caches when the disk fills.

```sh
# Not a heading: a comment in a code block about the heavy lock
make clean
```

### Caches

The build cache can grow large.

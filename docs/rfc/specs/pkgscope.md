# Package reference resolution

## Package reference namespaces

`pkgscope` models two namespaces with a package of the same name.
An omitted namespace must resolve to the function's namespace for reads and package events.
An explicit foreign reference must stay distinct so validation can reject it.
The builder checks the live reference again before it writes status.

The model includes the builder write check for the follow-up builder change.
This change covers package reads and event matching.

## Expected failures

- `pkgscope-defaultread.cfg` reads an omitted namespace literally and violates `Routed`.
- `pkgscope-defaultwatch.cfg` skips the watch for an implicit reference and violates `Watched`.
- `pkgscope-keepexplicit.cfg` redirects an explicit foreign reference and violates `Distinct`.
- `pkgscope-recheck.cfg` writes status after a function changes its reference and violates `Current`.

# Copy deck and claim ledger

Every factual claim on the page is listed here with its source. Claims marked
`UNCONFIRMED` come from the brief or from standard runner behaviour and must be
confirmed by the product owner before the page is published publicly.

## Confirmed by the brief

| Claim | Where |
|-------|-------|
| GitHub is the supported platform | nav, hero, FAQ |
| Runners are temporary, stable, and scalable | hero, design section |
| Compute covers public clouds, private clouds, bare metal, and personal devices | compute section, hero |
| The product compensates for CI capacity shortages | problem section |

## UNCONFIRMED product claims

| Claim | Where | Why it needs confirmation |
|-------|-------|---------------------------|
| Managed capacity is billed per minute | pricing, Team | Commercial terms are not fixed |
| Public repositories are free | pricing, Open source | Commercial terms are not fixed |
| Enterprise includes single sign-on and audit trails | pricing, Enterprise | Feature set is not fixed |
| Linux x86 and ARM64, macOS, and Windows are supported | FAQ | Platform support is not fixed |
| GPU capacity is available where the provider offers it | FAQ, bare metal | Depends on provider coverage |
| Spot and preemptible capacity is supported | pricing, compute | Depends on provider coverage |
| Runner identity is scoped to the job and expires with it | how it works | Security model needs an architecture confirmation |
| Code and artifacts never leave the customer perimeter on private clouds | compute | True only if runners write no logs or caches outside it |
| Runner labels are `labic-linux-x64` | how it works | Label names are not fixed |
| Concurrency follows the queue | hero, design | Capacity limits per plan are not fixed |

## Illustrative content

The terminal card is an example run, labelled as such. It contains no measured
performance figures. The page prints no prices, percentages, or multipliers,
and the test suite enforces that.

## Deliberately absent

- Competitor names and comparisons.
- Customer logos, testimonials, and case studies.
- Third-party provider logos (text labels only, to avoid trademark assets).
- Analytics, forms, cookies, and tracking.

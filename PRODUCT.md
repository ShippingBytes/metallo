# Product

## Register

product

## Users

Ops engineers and insiders managing **large fleets of bare-metal servers**. They
live in terminal-adjacent, often dark environments (NOC, on-call, a browser tab
next to five shells). Their context is a discovery/scan/provision run in progress
— racks coming online over Redfish, hosts moving through inspect → place →
provision — and their job in any given moment is to **scan the dashboard for the
host that needs attention**: the one that's stuck, failed, or parked ambiguous.
They are expert users; density and legibility beat hand-holding. They use this
daily, not once.

## Product Purpose

Prospect is a standalone, discovery-first bare-metal provisioning control plane.
It exists so a small team can drive a large fleet from first Redfish ping to a
provisioned, cloud-init-seeded OS **without per-host hand-holding**: one discovery
scan, then the reconciler + action engine inspect, place (CEL rules over facts +
labels), and provision the whole rack. Success looks like a fleet that is **calm
and green at steady state** — the only thing that draws the eye is the host that
needs a human. The UI's job is to make state, facts, actions, and their step logs
traversable at a glance, not to impress.

## Brand Personality

**Calm, precise, trustworthy.** Expert confidence, not flash. Boring on purpose.
Modern 2026 primitives (dark-first, OKLCH tokens, system fonts, server-rendered
htmx), not 2008 admin chrome. The interface should feel like a well-instrumented
machine room readout: quiet when everything is fine, unambiguous when it isn't.

## Anti-references

- The cream / sand / beige warm-neutral body background — the saturated AI default
  of 2026. No `--paper` / `--cream` / `--sand` / `--linen` tokens.
- Gradient text, glassmorphism, decorative blur.
- Side-stripe accent borders (`border-left` as a colored accent).
- The SaaS hero-metric template (big number + small label + gradient accent).
- Identical card grids; nested cards.
- Tiny uppercase tracked "eyebrows" above every section; `01/02/03` section
  markers as default scaffolding.
- "Every state is a different bright color" admin panels where nothing recedes and
  the operator can't tell signal from noise.

## Design Principles

1. **Calm at steady state, loud at the exception.** The fleet reads neutral/success
   until something needs a human; problems (failed, ambiguous) are the only
   saturated color on the page.
2. **Boring is a feature.** Density and legibility over chrome. An experienced
   operator should scan a 200-host table in one glance.
3. **Show the work, not the marketing.** State, facts, actions, and step logs are
   the product. No decorative motion, imagery, or flourish.
4. **Respect the operator's environment.** Dark-first, terminal-adjacent, low
   chrome, keyboard-friendly. Full light variant for those who want it.
5. **Standards over invention.** Server-rendered htmx, OKLCH design tokens, system
   font stacks, no build step, no framework fashion.

## Accessibility & Inclusion

- **Colorblind-safe:** state is never encoded by hue alone. Pills carry text
  labels; `failed` and `ambiguous` differ in both color and label, not just hue.
- **Contrast:** body text ≥4.5:1 against background; ink-vs-bg ≥7:1. Placeholder
  and muted text meet the same 4.5:1, not a washed-out gray.
- **Themes:** full dark (default) and light variants, both first-class.
- **Motion:** `prefers-reduced-motion` honored for any motion (none planned by
  default; any addition must respect it).
- **Density:** tables stay navigable and readable at fleet scale without horizontal
  scroll on common widths.
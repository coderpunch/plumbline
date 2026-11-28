# Plumbline

Plumbline is a self-hosted, scalable orchestrator for the Renovate CLI on
Kubernetes. It has these properties:

- It gives the features of Mend Renovate Enterprise Edition.
- It runs each Renovate job in its own Kata Containers microVM.
- It has a shared cache of upstream packages, the depot. The depot cuts
  repeated requests to the same registries and APIs, so fewer jobs hit rate
  limits.

Plumbline is not an official Renovate product. It is not a Mend product.

## Status

The repository contains only the specification, Draft 0.1 of 2026-11-28.
It contains no code yet.

## Specification

Start with [docs/specification/README.md](docs/specification/README.md).
It lists the parts, the conventions and the decisions of the owner.

| Part | Content |
| --- | --- |
| [01-requirements.md](docs/specification/01-requirements.md) | Functional and non-functional requirements |
| [02-architecture.md](docs/specification/02-architecture.md) | Components, trust boundaries, flows and the prototype port map |
| [03-data-model.md](docs/specification/03-data-model.md) | PostgreSQL schema, queue, leader lease, logs and retention |
| [04-discovery-scheduling.md](docs/specification/04-discovery-scheduling.md) | Platforms, discovery, schedulers, webhooks and queues |
| [05-execution.md](docs/specification/05-execution.md) | Job execution in Kata microVMs |
| [06-depot.md](docs/specification/06-depot.md) | The shared upstream cache and rate governance |
| [07-api-reporting-events.md](docs/specification/07-api-reporting-events.md) | APIs, reporting, package index and events |
| [08-auth-rbac-ui.md](docs/specification/08-auth-rbac-ui.md) | Authentication, RBAC and the Web UI |
| [09-configuration.md](docs/specification/09-configuration.md) | Configuration reference |
| [10-operations.md](docs/specification/10-operations.md) | HA, scaling, observability, upgrades and backup |
| [11-security.md](docs/specification/11-security.md) | Security model and threat model |
| [12-h3xinfra-deployment.md](docs/specification/12-h3xinfra-deployment.md) | Reference deployment on h3xinfra |
| [13-testing-milestones.md](docs/specification/13-testing-milestones.md) | Tests, acceptance and milestones |
| [appendix-a-ee-parity.md](docs/specification/appendix-a-ee-parity.md) | EE parity map |
| [appendix-b-decisions.md](docs/specification/appendix-b-decisions.md) | Decision records |

## Reference: the Renovate product family specification

[docs/reference/renovate-specification/](docs/reference/renovate-specification/README.md)
specifies the Renovate OSS CLI, Mend Renovate CE, Mend Renovate EE and
Mend Renovate Cloud. It is the baseline that Plumbline must match. The
Plumbline specification cites it as "Renovate spec Section N.M".

## Sources outside this repository

The research evidence of both specifications is not in this repository. It
is on the local disk of the `h3xinfra-private` checkout. Git ignores the
`evidence/` directory there.

| Evidence | Directory |
| --- | --- |
| Plumbline design: research, proposals, judge scores and reconciliation records | `evidence/2026-11-28-plumbline-design/` |
| Renovate specification: saved pages, registry reads and scripts (the `spec/` paths) | `evidence/2026-11-28-renovate-specification/` |

## License

The owner did not choose a license yet. ADR-018 recommends the MIT License.
Without a `LICENSE` file, the copyright holder keeps all rights.

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md).

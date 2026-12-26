# Contributing

Thank you for helping. Bug reports, documentation fixes, ideas and code are all welcome.
Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

Read [AGENTS.md](AGENTS.md) before you change something. It has the rules for this repository,
and they are the same for people and for AI agents of any vendor. Above all:
[security, stability and performance](docs/development.md#security-stability-and-performance)
come before features. AI tools are welcome; you answer for what you submit with them.

## Report a bug or suggest a feature

Search the [issues](https://github.com/Ken501/proxmox-operator/issues) first, then open a
new one. For a bug, include what
[Asking for help](docs/troubleshooting.md#asking-for-help) lists. For a feature, describe
the problem before the solution. Report security problems [privately](SECURITY.md).

## Change something

1. Every bug fix and feature has an issue. If there is none, open one; for anything larger
   than a small fix, do it before you start, so we agree on the approach.
2. Fork the repository and create a branch.
3. Make the change, with tests and documentation. [Development](docs/development.md)
   explains the layout, the commands and how to change the API.
4. Run what CI runs:

   ```bash
   make verify lint test helm-lint
   make e2e-kind   # for changes to HostConfig; needs Docker, kind and Helm
   ```

5. Test it on a real Proxmox VE when it changes how the operator behaves. Unit tests aren't
   enough: [what to test, and what to do without one](docs/development.md#before-you-open-a-pull-request).
6. Open a pull request and fill in the template, starting with `Closes #<issue>`. A
   maintainer adds the [labels](docs/development.md#issues-and-labels).

Keep a pull request to one topic. Examples use `example.com`, `pve1` and the
documentation addresses `192.0.2.0/24`, never real infrastructure.

## Write documentation

The reader may be new to Kubernetes and Proxmox. Say what to do, then why. Use short
sentences, commands that can be copied, and the output to expect. Describe what the code
does today, and mark anything else as planned.

## License

Contributions are licensed under the project's [GPL-3.0 license](LICENSE).

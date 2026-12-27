# Contributing

Thank you for helping. Bug reports, documentation fixes, ideas and code are all welcome.
Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

Read [AGENTS.md](AGENTS.md) before you change something. It has the rules for this repository,
and they are the same for people and for AI agents of any vendor. Above all:
[security, stability and performance](docs/development.md#security-stability-and-performance)
come before features. AI tools are welcome; you answer for what you submit with them.

## Report a bug or suggest a feature

You don't need to write code, build the operator or test anything. Telling us what you miss, or
what went wrong, is a contribution too.

1. Search the [issues](https://github.com/Ken501/proxmox-operator/issues). If yours is there, add
   a 👍 or what you know about it.
2. Otherwise [open a new one](https://github.com/Ken501/proxmox-operator/issues/new/choose) and fill
   in the form. Report security problems [privately](SECURITY.md) instead.

What happens then shows in the labels:

| Label | Meaning |
|---|---|
| `needs triage` | It's new, and nobody has looked at it yet. The form adds this label by itself. |
| `accepted` | It was reviewed, makes sense and is in the queue for a future release. |
| `in progress` | Somebody works on it. |

A comment says what was decided and why. If something is unclear, you get a question there first. An
issue that doesn't fit the project is closed with the reason, and you can always answer. When it is
released, the issue is closed by the change that did it.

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

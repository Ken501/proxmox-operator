# Description

Closes #

<!-- What changes and why. Every fix and feature has an issue; delete the line above for docs,
CI and dependency updates. -->

## Type of change

- [ ] Component version update
- [ ] Bug fix (non-breaking change which fixes an issue)
- [ ] New feature (non-breaking change which adds functionality)
- [ ] Breaking change (fix or feature that would cause existing functionality to not work as expected)

## Release

Add one label. Merging tags a release from it (README → Versioning):

- `release:major`: breaking change
- `release:minor`: new feature
- `release:patch`: bug fix or CVE patch (the default when no label is set)
- `release:skip`: docs or CI only, no release

# How Has This Been Tested?

<!-- What you ran and what it showed. Unit tests aren't enough for a change in behaviour: say what
you tested on a real Proxmox VE, its version and the kind of storage, or that you couldn't. No
addresses or host names. What to test:
https://github.com/Ken501/proxmox-operator/blob/main/docs/development.md#before-you-open-a-pull-request -->

# Checklist:

- [ ] Contains critical updates to be introduced in order from sbox/dev/stage -> prod
- [ ] I have performed a self-review of my own code
- [ ] I have commented my code, particularly in hard-to-understand areas
- [ ] I have made corresponding changes to the documentation
- [ ] My changes generate no new warnings
- [ ] It meets the rules on [security, stability and performance](https://github.com/Ken501/proxmox-operator/blob/main/docs/development.md#security-stability-and-performance)
- [ ] I have added tests that prove my fix is effective or that my feature works
- [ ] I tested it on a real Proxmox VE, or said above why not
- [ ] Any dependent changes have been merged and published in downstream modules

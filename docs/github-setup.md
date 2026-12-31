# GitHub setup

These settings can't be stored in files, so someone with admin rights has to make
them once.

1. **Owners.** Copy `.github/CODEOWNERS.example` to `.github/CODEOWNERS` and put in
   real names.
2. **Branch protection for `main`** (Settings, Rules): require a pull request with
   one approval, approval from code owners, dismissal of old approvals after new
   changes, and the check `passed`, plus `analyze` if the repository is public. Block force pushes.
3. **Release approval** (Settings, Environments): create `production`, add required
   reviewers and allow only tags matching `v*`.
   Add the secret `KUBECONFIG_DATA` (base64; an account limited to the `ferry`
   namespace) and the variable `HELM_VALUES` (your chart values).
4. **Tags** (Settings, Rules): restrict who can create `v*` tags.
5. **Security** (Settings, Code security): turn on Dependabot alerts, secret
   scanning and push protection. CodeQL is free for public repositories; private
   ones need a licence.

## Private or public

GitHub gives private repositories a limited number of free minutes, and one full run of the
checks uses a good part of them. While the repository is private:

- The weekly run only covers the code style, the chart and known vulnerabilities.
- CodeQL doesn't run, because it needs a licence there. gosec still does.
- Dependabot only suggests security updates.

The first two change by themselves when the repository is public. For the third, remove the
limits in `.github/dependabot.yml`.

To release, push a tag such as `v0.2.0`. If the new version doesn't become
healthy, Helm goes back to the previous one.

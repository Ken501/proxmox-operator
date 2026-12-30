# Let people sign in to the web page

The [web page](web-page.md) can have an address of its own, where people sign in. You choose how:

| You want | Use |
|---|---|
| accounts with a password, and no other service | [accounts of your own](#accounts-with-a-password) |
| accounts people already have | [GitHub](#github), [GitLab](#gitlab), [Google](#google), [Microsoft Entra ID](#microsoft-entra-id), [LDAP or Active Directory](#ldap-or-active-directory), [another OpenID Connect provider](#another-openid-connect-provider) or [SAML](#saml) |
| a provider that you already run, used directly | [your own provider](#use-your-own-provider-instead) |

The first two use [Dex](https://dexidp.io), which the chart brings as an optional subchart: Dex's own official chart.
When `dex.enabled` is off, nothing of it is deployed. You can offer several ways at once.

## How access works

Signing in says who someone is. Whether they may see the page depends on their **groups**: they need to be in one of
`ui.signIn.allowedGroups`. Everyone else is refused, also with the right password. What a group is called depends on
the service; each section below says it. Members of `ui.actions.groups` may see the page too, and
[take actions](web-page.md#let-people-take-actions) on it.

Groups are read when someone signs in. A session lasts 8 hours, so a person who leaves a group keeps their access until
then. To end all sessions at once, restart the page:

```bash
kubectl -n proxmox-operator rollout restart deployment/proxmox-operator-ui
```

## Set it up

You need the page itself, as in [the first steps of its guide](web-page.md#1-create-a-token-that-may-only-read), a DNS
name for it, and HTTPS for that name, usually from an ingress controller.

**1. Create the Secret `proxmox-operator-dex-secrets`.** It has the password that the page and Dex use between them,
as `clientSecret`, and later the secrets of the ways to sign in:

```bash
kubectl -n proxmox-operator create secret generic proxmox-operator-dex-secrets \
  --from-literal=clientSecret="$(openssl rand -hex 32)"
```

**2. Turn it on,** together with at least one way to sign in from the sections below:

```yaml
ui:
  enabled: true
  existingSecret: proxmox-ui
  url: https://proxmox.example.com
  signIn:
    enabled: true
    allowedGroups:
      - admins
  ingress:
    enabled: true
    className: nginx
dex:
  enabled: true
  config:
    # one or more of the ways below
```

The page passes requests under `/dex` on to Dex, so there is no second address or certificate to care for.

**Secrets never belong in the values.** Put them in the Secret, and write their name with a `$` in `connectors`, such
as `$GITHUB_CLIENT_SECRET`. To add one to the Secret:

```bash
kubectl -n proxmox-operator patch secret proxmox-operator-dex-secrets \
  -p '{"stringData":{"GITHUB_CLIENT_SECRET":"<the secret>"}}'
```

Dex restarts by itself when you change `dex.config`. After changing only the Secret, or `ui.url`, restart it:

```bash
kubectl -n proxmox-operator rollout restart deployment/proxmox-operator-dex
```

## Accounts with a password

For a few people, without any other service. You create the accounts in the values; there is no page to register or to
change a password.

1. **Choose a password and make its hash.** The hash can't be turned back into the password. This asks for the
   password, so it doesn't end up in your shell's history:

    ```bash
    docker run --rm -it httpd:2.4-alpine htpasswd -nBC 12 alex
    ```

    It prints `alex:$2y$12$...`. The part after `alex:` is the hash.

2. **Put the hash in the Secret.** Keep the single quotes, since it has `$` signs:

    ```bash
    kubectl -n proxmox-operator patch secret proxmox-operator-dex-secrets \
      -p '{"stringData":{"ALEX_HASH":"$2y$12$..."}}'
    ```

3. **Add the account:**

    ```yaml
    dex:
      config:
        enablePasswordDB: true
        staticPasswords:
          - email: alex@example.com
            username: alex
            userID: alex
            groups: [admins]
            hashFromEnv: ALEX_HASH
    ```

People sign in with the **email address**; no mail is ever sent to it. You make up the groups. `userID` must be
different for everyone.

- **Another account:** add an entry to the list, and its hash to the Secret.
- **Another password:** put the new hash in the Secret, and restart Dex.
- **Remove an account:** remove its entry, and restart the page to end its session.

Everyone together may send 20 passwords at once, and one more every 3 seconds, to make guessing slow. Someone who
guesses can therefore keep others from signing in for as long as it lasts; those who are signed in don't notice. Use long
passwords, and an account from another service where you can.

## Accounts from another service

Each service needs to know the page. You register it there as an application, with this address to send people back
to, which is the same for all:

```text
https://proxmox.example.com/dex/callback
```

The service gives you a client ID and a client secret. The examples go under `dex.config.connectors`, which is a list;
`id` is a name of your choice. `$PAGE_URL` is filled in for you.

### GitHub

Create an OAuth app under **Settings → Developer settings → OAuth apps** of your organization or account.

```yaml
dex:
  config:
    connectors:
      - type: github
        id: github
        name: GitHub
        config:
          clientID: <the client ID>
          clientSecret: $GITHUB_CLIENT_SECRET
          redirectURI: $PAGE_URL/dex/callback
          orgs:
            - name: my-org
```

**Groups** are the teams, as `organization:team`. For the team `homelab`, set `allowedGroups: ["my-org:homelab"]`.
Only members of the organizations you list can sign in. An organization may have to approve the app first.

### GitLab

Create an application under **Preferences → Applications**, or for a group, with the scopes `read_user` and `openid`.

```yaml
dex:
  config:
    connectors:
      - type: gitlab
        id: gitlab
        name: GitLab
        config:
          baseURL: https://gitlab.com
          clientID: <the application ID>
          clientSecret: $GITLAB_CLIENT_SECRET
          redirectURI: $PAGE_URL/dex/callback
          groups:
            - my-group
```

**Groups** are GitLab's groups by their path, such as `my-group` or `my-group/homelab`. For a GitLab of your own, set
`baseURL`.

### Google

Create an OAuth client of the type "Web application" in the Google Cloud console.

```yaml
dex:
  config:
    connectors:
      - type: google
        id: google
        name: Google
        config:
          clientID: <the client ID>
          clientSecret: $GOOGLE_CLIENT_SECRET
          redirectURI: $PAGE_URL/dex/callback
          hostedDomains:
            - example.com
```

**Groups need more here:** Google doesn't send them. Dex can ask for them with a service account of a Google Workspace;
see [Dex's page on Google](https://dexidp.io/docs/connectors/google/). A private Google account has no groups, so it
can't get in: use one of the other ways.

### Microsoft Entra ID

Register an application in Entra ID, create a client secret, and give it the delegated permission
`Directory.Read.All` with an administrator's consent, which Dex needs to read groups.

```yaml
dex:
  config:
    connectors:
      - type: microsoft
        id: microsoft
        name: Microsoft
        config:
          clientID: <the application ID>
          clientSecret: $MICROSOFT_CLIENT_SECRET
          redirectURI: $PAGE_URL/dex/callback
          tenant: <the tenant ID>
          groups:
            - Homelab admins
```

**Groups** go by their display name, such as `Homelab admins`. Set `tenant` to your own, so that nobody from another
organization can sign in.

### LDAP or Active Directory

People sign in with their directory account on Dex's page. Dex looks them up with an account that may read the
directory.

```yaml
dex:
  config:
    connectors:
      - type: ldap
        id: ldap
        name: Directory
        config:
          host: ldap.example.com:636
          bindDN: cn=reader,dc=example,dc=com
          bindPW: $LDAP_PASSWORD
          userSearch:
            baseDN: ou=people,dc=example,dc=com
            filter: "(objectClass=person)"
            username: uid
            idAttr: uid
            emailAttr: mail
            nameAttr: cn
          groupSearch:
            baseDN: ou=groups,dc=example,dc=com
            filter: "(objectClass=groupOfNames)"
            userMatchers:
              - userAttr: DN
                groupAttr: member
            nameAttr: cn
```

**Groups** are the `nameAttr` of the groups found, here their `cn`. For Active Directory, use `sAMAccountName` for
`username` and `idAttr`, `(objectClass=user)` for people, and `(objectClass=group)` for groups.

Dex uses LDAPS on port 636. If a CA of your own signed the server's certificate, give it as `rootCAData`, in Base64.
With the chart's `networkPolicy`, allow the port in `networkPolicy.extraDexEgress`.

### Another OpenID Connect provider

Such as Keycloak, Authentik or Okta. Use it through Dex when you want to offer it next to other ways; alone, it can also
be [used directly](#use-your-own-provider-instead).

```yaml
dex:
  config:
    connectors:
      - type: oidc
        id: keycloak
        name: Keycloak
        config:
          issuer: https://keycloak.example.com/realms/home
          clientID: proxmox-page
          clientSecret: $KEYCLOAK_CLIENT_SECRET
          redirectURI: $PAGE_URL/dex/callback
          insecureEnableGroups: true
          scopes: [profile, email]
```

**Groups** are what the provider sends in its claim `groups`; many need to be told to send it. Dex only passes them on
with `insecureEnableGroups`. The name warns that the groups are as old as the sign-in, which is true for every way
here. While this provider can't be reached, the other ways you offer keep working.

### SAML

```yaml
dex:
  config:
    connectors:
      - type: saml
        id: saml
        name: Company sign-in
        config:
          ssoURL: https://sso.example.com/saml
          caData: <the provider's certificate as PEM, in Base64>
          redirectURI: $PAGE_URL/dex/callback
          usernameAttr: name
          emailAttr: email
          groupsAttr: groups
```

**Groups** are the values of the attribute in `groupsAttr`. Use another way if you can: Dex's developers no longer
maintain this connector well, and [say so](https://dexidp.io/docs/connectors/saml/).

### More

Dex knows [more services](https://dexidp.io/docs/connectors/), such as Gitea, Bitbucket and OpenShift. They work in
the same way.

## Use your own provider instead

If you already run an OpenID Connect provider, the page can use it without the chart's Dex. Register the page there as a
client, with the address to come back to `https://proxmox.example.com/auth/callback`, without `/dex`.

```bash
kubectl -n proxmox-operator create secret generic proxmox-ui-signin \
  --from-literal=clientSecret='<the client secret>'
```

```yaml
ui:
  signIn:
    enabled: true
    issuer: https://keycloak.example.com/realms/home
    clientID: proxmox-page
    existingSecret: proxmox-ui-signin
    allowedGroups:
      - admins
    scopes: [profile]
```

The ID token must have the person's groups as a list. `groupsClaim` is the claim's name. Some providers, such as Dex, only
send them when asked with the scope `groups`, which is asked for by default; others refuse scopes that they don't know,
so set `scopes` to what yours has. If a CA of your own signed the provider's certificate, set `caConfigMap`.

**The Dex of Argo CD** works too: add a client under `staticClients` in the `dex.config` of the ConfigMap `argocd-cm`.
The issuer is `https://<your Argo CD>/api/dex`.

## When it doesn't work

The logs say more than the page does:

```bash
kubectl -n proxmox-operator logs deployment/proxmox-operator-ui
kubectl -n proxmox-operator logs deployment/proxmox-operator-dex
```

| What you see | What it means |
|---|---|
| "aren't in a group that may see this page" | signing in worked, but no group matches `allowedGroups`. The names must be exactly the same, and upper and lower case matter |
| "The sign-in provider can't be reached" | Dex isn't running, for example because of a mistake in `dex.config`, or it still has an earlier `ui.url`: restart it |
| "This sign-in has expired or began in another browser" | signing in took more than 10 minutes, or the browser blocks the page's cookies |
| "Too many attempts to sign in" | the limit on passwords; it passes by itself |
| `421 Misdirected Request` | something opens the page under another address than `ui.url` |
| the service complains about a redirect address | the one registered there isn't exactly `https://<your address>/dex/callback` |
| Dex's pod waits with `CreateContainerConfigError` | the Secret `proxmox-operator-dex-secrets` doesn't exist |

**Keep in mind:** the page, Dex and the ingress controller talk to each other over plain HTTP inside the cluster. Use the
chart's `networkPolicy` to let only the page reach Dex, or encrypt the cluster's network, if others can listen there.

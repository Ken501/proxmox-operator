# See the cluster on a web page

The operator comes with a web page that shows your Proxmox cluster as a map: its nodes, the VMs, containers and
templates on them, and the storages, each with its state and what is wrong. The VMs in the operator's pool are
marked.

The page only shows things: it can't start, stop or change anything. It is off by default, and runs in a pod of its
own, so a problem with it can't affect the operator or your VMs.

There are two ways to open it:

- **With `kubectl port-forward`,** as set up below. The page then only listens inside its pod, and whoever may use
  port-forward in the operator's namespace can see it.
- **At an address of its own,** where people [sign in](#let-people-sign-in) with an account they already have. Only
  members of the groups you choose get in.

## 1. Create a token that may only read

Don't use the operator's token: it may change VMs. How much the page shows depends on what you give the new token.
Run one of these as `root` on a Proxmox node.

**The whole cluster**, with Proxmox's own role for reading:

```bash
pveum user add proxmox-ui@pve
pveum acl modify / --users proxmox-ui@pve --roles PVEAuditor
pveum user token add proxmox-ui@pve page --privsep 0
```

**Only the operator's VMs**, here in the pool `proxmox-operator`:

```bash
pveum role add ProxmoxOperatorUI --privs "VM.Audit Pool.Audit"
pveum user add proxmox-ui@pve
pveum acl modify /pool/proxmox-operator --users proxmox-ui@pve --roles ProxmoxOperatorUI
pveum user token add proxmox-ui@pve page --privsep 0
```

The page then shows the nodes these VMs run on as "unknown", because the token may not read them. It says which
permission is missing.

The last command prints the token's secret **once**. Put it in a Secret:

```bash
kubectl -n proxmox-operator create secret generic proxmox-ui \
  --from-literal=tokenID='proxmox-ui@pve!page' \
  --from-literal=tokenSecret='<the token secret>'
```

## 2. Turn the page on

In your Helm values:

```yaml
ui:
  enabled: true
  existingSecret: proxmox-ui
```

The address of Proxmox, and whether its certificate is checked, are the operator's `proxmox.*` values.

## 3. Open it

```bash
kubectl -n proxmox-operator port-forward deploy/proxmox-operator-ui 8082
```

Then open <http://localhost:8082>. The Deployment's name begins with the name of your Helm release when that isn't
`proxmox-operator`. The local port may be another one, such as `9000:8082`, but the address has to be
`localhost`: the page refuses other names, so that no website can read it through your browser.

## Let people sign in

The page works with any OpenID Connect provider, such as [Dex](https://dexidp.io) or
[Keycloak](https://www.keycloak.org). You run the provider yourself; the chart doesn't bring one. You also need
HTTPS for the page's address, usually from an ingress controller.

1. **Register the page at the provider** as a client, with the address to come back to
   `https://proxmox.example.com/auth/callback`. In Dex:

    ```yaml
    staticClients:
      - id: proxmox-page
        name: Proxmox cluster
        secretEnv: PROXMOX_PAGE_SECRET
        redirectURIs:
          - https://proxmox.example.com/auth/callback
    ```

2. **Put the client's secret in a Secret** with the key `clientSecret`:

    ```bash
    kubectl -n proxmox-operator create secret generic proxmox-ui-signin \
      --from-literal=clientSecret='<the client secret>'
    ```

3. **Turn it on:**

    ```yaml
    ui:
      enabled: true
      existingSecret: proxmox-ui
      url: https://proxmox.example.com
      signIn:
        enabled: true
        issuer: https://dex.example.com
        clientID: proxmox-page
        existingSecret: proxmox-ui-signin
        allowedGroups:
          - my-org:homelab
      ingress:
        enabled: true
        className: nginx
    ```

Someone who signs in but isn't in one of the groups is refused. A session lasts 8 hours. The groups are read when
someone signs in, so a person who leaves a group can keep looking until their session ends; restarting the page's pod
ends all sessions at once. The pod's log says who signed in and who was refused.

The page runs without your provider, but nobody can sign in while it is away. If a CA of your own signed the
provider's certificate, put it in a ConfigMap and set `ui.signIn.caConfigMap`. If the page is refused with
`421 Misdirected Request`, something opens it under another address than `ui.url`.

### With GitHub teams

GitHub alone isn't enough, since it is no OpenID Connect provider for this. Dex with its
[GitHub connector](https://dexidp.io/docs/connectors/github/) is, and gives the teams of an organization as groups:
the team `homelab` of `my-org` is the group `my-org:homelab`.

### With the Dex of Argo CD

If you have Argo CD with its own Dex, the page can use that. Add the client from step 1 under `staticClients` in the
`dex.config` of the ConfigMap `argocd-cm`. This adds a client and changes nothing about signing in to Argo CD. The
issuer is `https://<your Argo CD>/api/dex`.

## What the states mean

| State | Means |
|---|---|
| running, online, available | all is well |
| in progress | Proxmox works on it, for example clones it or backs it up |
| filling up, almost full | a storage has 85%, or 95%, in use |
| failed, offline | the cluster doesn't reach the node, or Proxmox HA gave up on the VM |
| stopped | it is off |
| unknown, not available | Proxmox doesn't know, or the token may not read it; select the item to see why |

The page asks for news every 5 seconds while its tab is visible. Proxmox gets at most one round of questions in that
time, however many people look.

It never shows descriptions, cloud-init data or passwords.

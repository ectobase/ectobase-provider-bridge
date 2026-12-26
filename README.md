# ectobase-provider-bridge

**Archived in December 2026.** ectobase is no longer tested with this provider, and
its last version here does not work with current versions of core. The network
provider that is maintained is
[ectobase-provider-evpn](https://github.com/ectobase/ectobase-provider-evpn).

A network provider for [ectobase](https://github.com/ectobase/ectobase) that
attaches Machines to a Linux bridge which already exists on their host.

**It demonstrates a second network provider beside evpn, and is not meant for
production as it is.** It is small on purpose: it shows what such a provider
takes, and that core needs no change for it.

It gives a Machine layer 2 access to whatever the operator connected the
bridge to. It gives nothing else: no overlay between hosts, no address
management, no isolation between the Machines on a bridge, no fencing and no
live migration. As nothing can cut a lost host off this network, a Machine waits
for its host instead of starting a second time elsewhere.
[docs/operations.md](docs/operations.md) says what that means in operation, and
how to install it.

## Parts

| Part | Runs | Does |
|---|---|---|
| `ectobase-bridge-controller` | in central | embeds core's `pkg/networkprovider`: resolves a grant's `BridgeNetwork` and checks it against the allowed bridges. Serves the ERI `NetworkRuntime` it needs in the same process, which only records who holds what |
| `ectobase-bridge-node` | on every host | the ERI `NetworkPlugin`: one tap for each attachment, as a port of the bridge |
| `deploy/helm/ectobase-provider-bridge` | | the chart of both, the CRD, and the Job that registers the provider |

The API is one kind. A Machine's interface names it in `attachment.ref`:

```yaml
apiVersion: bridge.ectobase.dev/v1alpha1
kind: BridgeNetwork
metadata: {name: lan, namespace: tenant-a}
spec:
  bridge: br0   # one of the provider's allowedBridges
  mtu: 1400     # optional: the guest's MTU, at most the bridge's
```

## What the node agent touches

Only the taps it made. A tap's name (`ebt` and 12 hex digits) and its alias
(`bridge.ectobase.dev/attachment=<id>`) both derive from the attachment, and
the agent changes or deletes an interface only if both match. It never
creates, deletes or configures a bridge, and refuses one that is not in
`allowedBridges`.

## Development

`nix develop` has the tools.

| Command | Does |
|---|---|
| `make test` | unit tests, both ERI conformance suites, and the controller against a real central (envtest) with the chart's RBAC. No root |
| `make test-vm` | the node agent against real bridges and taps, conformance included, in a NixOS VM (needs `/dev/kvm`) |
| `make lint`, `make test-chart` | golangci-lint; the chart's lint, schemas and golden file |
| `make generate`, `make chart-golden` | the CRD and deepcopy functions; the golden file |
| `make test-images` | builds both images, loads them into Docker, and runs each binary with `--help` |
| `make bump-core REV=<commit>` | requires another published core commit, and updates `nix/vendor-hash` |

The images are the flake's `image-ectobase-bridge-controller` and
`image-ectobase-bridge-node`.

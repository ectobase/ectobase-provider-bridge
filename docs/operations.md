# Operating the bridge provider

Use it to give Machines an interface in a network that the hosts are already
connected to, such as a lab LAN or a management VLAN. For tenant networks
that span hosts, use a provider with an overlay.

## What it does not guarantee

- **No network between hosts.** A bridge is local to its host. Two Machines
  on `br0` of different hosts reach each other only if you connected both
  bridges to one network.
- **No fencing.** A Fence makes the provider refuse the fenced epoch from
  then on. It does not stop a host that still runs the Machine: that host's
  guest keeps sending with the same MAC and IP address. The provider
  therefore declares neither `subject-fencing` nor `generation-fencing`, and no
  exclusion guarantee. Its `Enforced` entry on the Fence of a lost host says in
  its message that the interfaces were not cut off there.
- **Your class accepts that.** Core creates no interface of a class whose
  `hostFencing` is `Required`, the default, on a provider that declares neither.
  A class of this provider must say `hostFencing: NotRequired`. With
  it, and core's default recovery policy `FenceAndRecover`, a Machine whose
  host is lost starts on another host without waiting for a proof that the
  first one is off.
- **The remaining risk.** A host that is lost to the control plane may still
  run. Its guest then uses the same MAC and IP address as the recovered
  Machine, for as long as both are on the network. The disk stays protected:
  the storage provider fences the lost host as for any other network. If two
  copies on the bridge would do harm, give the MachineClass the recovery
  policy `Wait` or `Manual`. `Wait` fences the disk at once and holds the
  Machine; `Manual` does nothing until you ask. Make sure that the lost host
  is off or disconnected, then ask for the recovery:

  ```sh
  kubectl annotate machine <name> -n <namespace> compute.ectobase.dev/recover=<epoch>
  ```

- **No live migration**, whatever the class allows.
- **No isolation.** A guest can use any MAC and IP address on the bridge.
  Every Machine whose namespace may create a `BridgeNetwork` can reach every
  allowed bridge. Allow no bridge that tenants must not reach.
- **No addresses.** The guest gets a MAC that stays the same for the
  Machine's interface; its IP address comes from a DHCP server on the
  network, or from the guest itself.

## Preparing the hosts

On every host that runs the node agent, before you install it:

1. Load the `tun` module.
2. Create every bridge in `allowedBridges` and bring it up. The agent reports
   not ready while one is missing, and the host then takes no new Machine on
   this provider. Attached Machines keep running.
3. Give every bridge a fixed MAC address (`ip link set br0 address ...`). A
   bridge without one takes the lowest address of its ports, and changes it
   as ports come and go. The agent gives its taps high addresses, but a
   bridge with no other port would still take a tap's.
4. Set the bridge's MTU. A tap takes it when it is made; the agent never
   changes the bridge's.
5. Allow the bridge's traffic in the host's firewall. Where
   `net.bridge.bridge-nf-call-iptables` is 1, as on most Kubernetes nodes,
   bridged frames pass the `FORWARD` chain, and its policy may drop them.

VLANs, spanning tree and the bridge's own address are yours too. On a bridge
with VLAN filtering a tap gets the bridge's default PVID.

## Installing

The chart goes into central, whose core chart brings the namespace
`ectobase-providers` and the provider's ClusterRole, and into the cluster of
every cell. `allowedBridges` must be the same in both.

```sh
# Central: the CRD, the controller and its registration.
helm install bridge deploy/helm/ectobase-provider-bridge \
  -n ectobase-bridge-system --create-namespace \
  --set 'allowedBridges={br0}' --set node.enabled=false
# Each cell: the node agent.
helm install bridge deploy/helm/ectobase-provider-bridge --skip-crds \
  -n ectobase-bridge-system --create-namespace \
  --set 'allowedBridges={br0}' --set controller.enabled=false
```

The node agent uses the host's network and hostPath volumes: a namespace with
Pod Security Admission needs the level `privileged`. Its socket goes into
`/run/ectobase/plugins`, the computelet's `--plugin-dir`.

Then, in central, label each ComputeCell whose hosts have the bridge, and
create a class:

```sh
kubectl label computecell cell-a bridge.ectobase.dev/br0=
```

```yaml
apiVersion: networking.ectobase.dev/v1alpha1
kind: NetworkAttachmentClass
metadata: {name: bridge}
spec:
  plugin: bridge.ectobase.dev
  # The bridge cannot cut off a lost host: see "What it does not guarantee".
  hostFencing: NotRequired
```

A tenant creates a `BridgeNetwork` and names it in a Machine:

```yaml
interfaces:
  - name: eth0
    attachment:
      className: bridge
      ref: {apiGroup: bridge.ectobase.dev, kind: BridgeNetwork, name: lan}
```

## When a Machine gets no interface

| The NetworkAttachment says | Reason |
|---|---|
| `Ready=False`, `Invalid`, the bridge is not one of the allowed bridges | Change `allowedBridges` in every release, or use another BridgeNetwork. Core tries a refused grant again only when its spec changes: create the Machine again |
| `Ready=False`, `Invalid`, must reference a BridgeNetwork | the interface's `attachment.ref` names another kind |
| no NetworkAttachment, and the Machine says `NetworkReady=False`, `HostFencingUnavailable` | the class lacks `hostFencing: NotRequired` |
| it cannot read the BridgeNetwork | create it, in the Machine's namespace; the grant is retried |
| `NoProvider` | the controller does not run, or renews its Lease in another namespace than core's controller manager looks in (`controller.providerLeaseNamespace`) |
| Ready, but the Machine finds no cell or no host | no ComputeCell has the label, or no host's agent is ready |

On the host, the agent's log names the missing bridge, or the interface that
occupies a tap's name. It leaves such an interface alone; the attachment
stays refused until you remove it.

## Changing and removing it

- **A bridge.** `BridgeNetwork.spec` is immutable. Create another one, and
  another Machine interface.
- **`allowedBridges`.** After you remove a bridge, attached Machines keep
  their taps. A tap that is lost is not made again.
- **A BridgeNetwork in use.** Do not delete it: the Machine's next grant,
  after a recovery, cannot be prepared without it.
- **The agent's state** is `/var/lib/ectobase-bridge/node.json`. The agent
  does not start on a file it cannot read. The file keeps the ids of detached
  attachments until the host is rebooted, so that a delayed request cannot
  attach one again; it grows by a few hundred bytes for each interface the
  host has had since. It must outlive the agent's process and pod.
- **A reboot of the host.** The taps are gone, and so are the VMs. The agent
  sees that the kernel's boot id is another one than the file has, and starts
  with an empty record: it makes a tap only once core attaches an interface
  again. The record is kept, as after a restart of the agent alone, if that is
  in doubt: the boot id cannot be read, the file has none (an earlier version
  wrote it), or the host still has a tap of the agent although the boot id
  differs. The last is logged as an error: find out why the id changed. A kind
  node that is restarted has the boot id of its host, so its record is kept.
- **Uninstalling** leaves the NetworkPlugin `bridge.ectobase.dev` and the CRD.
  Every grant names the NetworkPlugin's UID. Delete it only when no Machine
  uses the provider: one created again under the name is another provider,
  and serves none of the earlier one's grants.

## What stays, and who removes it

This is the bridge provider's part of core's guide *Who cleans up what*
(`docs/cleanup.md`). It has nothing in a backend: a Fence leaves nothing behind.

| State | Removed when, and by whom | If it stays |
|---|---|---|
| Tap of an attachment, on the host | by the agent, at the Detach, also if its record was lost. A reboot ends it too | `ip link delete <tap>`, once no VM uses it. Its alias `bridge.ectobase.dev/attachment=<id>` says whose it is |
| Record of a detached attachment, in the host's `node.json` | not before the next reboot of the host (*Changing and removing it*, "The agent's state") | a few hundred bytes each |
| Who holds which interface, in the controller's memory | when the controller restarts | – |
| `BridgeNetwork` | when a user deletes it | – |
| NetworkPlugin and CRD | when an operator deletes them, after uninstalling | *Changing and removing it*, "Uninstalling" |

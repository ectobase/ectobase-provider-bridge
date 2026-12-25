# Operating the bridge provider

Use it to give Machines an interface in a network that the hosts are already
connected to, such as a lab LAN or a management VLAN. For tenant networks
that span hosts, use a provider with an overlay.

## What it does not guarantee

This provider demonstrates a second network provider beside evpn, and is not meant
for production as it is. In particular:

- **No network between hosts.** A bridge is local to its host. Two Machines
  on `br0` of different hosts reach each other only if you connected both
  bridges to one network.
- **No fencing.** A Fence makes the provider refuse the fenced epoch from
  then on. It does not stop a host that still runs the Machine: that host's
  guest keeps sending with the same MAC and IP address. The provider
  therefore declares neither `subject-fencing` nor `generation-fencing`, and no
  exclusion guarantee. Its `Enforced` entry on the Fence of a lost host says in
  its message that the interfaces were not cut off there.
- **So a Machine waits for its lost host.** A host that is lost to the control
  plane may still run, and a second copy of its guest would use the same MAC and
  IP address. The Machine does not start elsewhere, and says
  `Recovery=False/HostFencingUnavailable`. See
  [When a host is lost](#when-a-host-is-lost).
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
```

`hostFencing` is `Required` if the class does not name it. That is the safe choice
here: see [When a host is lost](#when-a-host-is-lost).

A tenant creates a `BridgeNetwork` and names it in a Machine:

```yaml
interfaces:
  - name: eth0
    attachment:
      className: bridge
      ref: {apiGroup: bridge.ectobase.dev, kind: BridgeNetwork, name: lan}
```

## When a host is lost

This is the limit of so simple a dataplane. ectobase does not start a VM twice, but
nobody can cut a lost host off this bridge. So a Machine here is less resilient to a
failing host than one on a network with a controller that can, such as evpn: it waits,
until the host is back or somebody has looked.

- **The host was only away.** The VM never stopped, and stays.
- **The host rebooted.** The Machine starts again by itself once the host is back,
  there or on another host.
- **The host does not come back.** You decide, in this order:
  1. End the VM: power the host off or reboot it. Nothing checks this. If the VM still
     runs there after step 3, two guests use the same MAC and IP address.
  2. Order the recovery in central. The Machine's `Recovery` condition has the epoch.
     The volumes are cut off now:

     ```sh
     kubectl annotate machine <name> -n <namespace> compute.ectobase.dev/recover=<epoch>
     ```

  3. Confirm on the Fence that the host is off, with your evidence:

     ```sh
     kubectl annotate fence <name>.e<epoch> -n <namespace> \
       runtime.ectobase.dev/host-exclusion-confirmed="powered off, ticket 4711"
     ```

  The Machine then starts on another host. The two annotations take the verbs `recover`
  on `machines` and `confirm-exclusion` on `fences`.

Until step 2 nothing of the Machine is cut off, its volumes neither. The order always
waits for step 3, also if you were faster than ectobase and it does not know of the loss
yet. With an interface on this bridge and another one on a network that can cut hosts
off, the Machine waits as well.

**To move a Machine off a host that works**, set `compute.ectobase.dev/reschedule` to a
new value instead. The host ends the VM itself, and there is nothing to confirm. `recover`
would cut off its disk and then wait for you, as nobody ends the VM on a host that works.

If your Machines rather start elsewhere at once, set `hostFencing: NotRequired` in the
class. The disk is safe then too, as the storage provider cuts the lost host off. But if
that host still runs, two guests use the same MAC and IP address for as long as both are
on the network. An interface keeps the choice it was created with.

## When a Machine gets no interface

| The NetworkAttachment says | Reason |
|---|---|
| `Ready=False`, `Invalid`, the bridge is not one of the allowed bridges | Change `allowedBridges` in every release, or use another BridgeNetwork. Core tries a refused grant again only when its spec changes: create the Machine again |
| `Ready=False`, `Invalid`, must reference a BridgeNetwork | the interface's `attachment.ref` names another kind |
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

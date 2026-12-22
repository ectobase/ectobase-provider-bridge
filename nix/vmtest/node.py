# The node agent's kernel tests (internal/node/kernel_test.go), as root in
# the VM. make test-vm runs this from the directory of the binaries.
import os

host.start()
host.wait_for_unit("multi-user.target")
for f in ["node.test", "ectobase-bridge-node"]:
    host.copy_from_host(os.path.join(os.getcwd(), f), f"/root/{f}")
print(host.succeed(
    "cd /root && chmod +x node.test ectobase-bridge-node && "
    "ECTOBASE_BRIDGE_NODE=/root/ectobase-bridge-node ./node.test -test.v -test.timeout=5m 2>&1"))

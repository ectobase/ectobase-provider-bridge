# Copyright ectobase contributors
# SPDX-License-Identifier: Apache-2.0
#
# The node agent against real bridges and taps, in one disposable NixOS VM.
# make test-vm runs the driver outside the Nix sandbox, so that
# copy_from_host hands the VM the test binary built in the dev shell: the VM
# shares the host's /nix/store.
{ pkgs }:
pkgs.testers.runNixOSTest {
  name = "node";
  nodes.host = {
    networking.firewall.enable = false;
    documentation.enable = false;
    boot.kernelModules = [ "bridge" "tun" "dummy" "veth" ];
    environment.systemPackages = [ pkgs.iproute2 ];
    # The marker without which the test refuses to touch a kernel.
    environment.etc."ectobase-bridge-disposable-vm".text = "";
  };
  testScript = builtins.readFile ./node.py;
}

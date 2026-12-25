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
    # The tests compare the settings of their interfaces: a DHCP client would bring
    # them up.
    networking.useDHCP = false;
    documentation.enable = false;
    boot.kernelModules = [ "bridge" "tun" "dummy" ];
    environment.systemPackages = [ pkgs.iproute2 ];
    # The bridges of the tests have no address of their own: udev would give
    # them one.
    systemd.network.links."00-bridge" = {
      matchConfig.Kind = "bridge";
      linkConfig.MACAddressPolicy = "none";
    };
    # The marker without which the test refuses to touch a kernel.
    environment.etc."ectobase-bridge-disposable-vm".text = "";
  };
  testScript = builtins.readFile ./node.py;
}

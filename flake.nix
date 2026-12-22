# Copyright ectobase contributors
# SPDX-License-Identifier: Apache-2.0
{
  description = "ectobase-provider-bridge development environment";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils, ... }:
    # The agent is Linux only (netlink); the VM test is x86_64.
    flake-utils.lib.eachSystem [ "x86_64-linux" ] (system:
      let
        pkgs = import nixpkgs { inherit system; };
        k8sSchemas = pkgs.callPackage ./nix/k8s-schemas.nix { };
      in
      {
        # The binaries and their images, tagged with the revision (a dirty
        # tree's ends in -dirty).
        packages = import ./nix/packages.nix {
          inherit pkgs;
          rev = self.shortRev or self.dirtyShortRev or "unknown";
        };

        # The node agent against real bridges and taps: make test-vm runs
        # its driver outside the sandbox, with the test binary it builds.
        checks.vm-node = import ./nix/vmtest { inherit pkgs; };
        # hack/test-chart.sh, offline (make test-chart runs it in the dev shell).
        checks.chart = pkgs.callPackage ./nix/chart-check.nix {
          inherit k8sSchemas;
          src = pkgs.lib.cleanSource ./.;
          chart = "deploy/helm/ectobase-provider-bridge";
          namespace = "ectobase-bridge-system";
          golden = "example";
          # The defaults render nothing: allowedBridges is required.
          skipDefaults = true;
        };

        devShells.default = pkgs.mkShell {
          packages = with pkgs; [ go golangci-lint gnumake git kubernetes-helm kubeconform ];
          # hack/test-chart.sh validates against these.
          ECTOBASE_K8S_SCHEMAS = k8sSchemas;
        };
      });
}

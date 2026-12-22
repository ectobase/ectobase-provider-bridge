# The binaries and their images (dockerTools). rev tags the images.
{ pkgs, rev }:
let
  lib = pkgs.lib;
  binaries = [ "ectobase-bridge-controller" "ectobase-bridge-node" ];
  bridge = pkgs.buildGoModule {
    pname = "ectobase-provider-bridge";
    version = rev;
    src = lib.cleanSource ../.;
    vendorHash = lib.fileContents ./vendor-hash;
    # One name at every revision: the modules are fetched again only when
    # go.mod or go.sum change.
    overrideModAttrs = _: { name = "ectobase-provider-bridge-go-modules"; };
    subPackages = map (b: "cmd/${b}") binaries;
    env.CGO_ENABLED = "0";
    ldflags = [ "-s" "-w" "-X github.com/ectobase/ectobase-provider-bridge/internal/bridge.Version=${rev}" ];
    # make test runs the tests (envtest).
    doCheck = false;
  };
  # One binary per package, so that an image holds only its own.
  bin = name: pkgs.runCommand name { meta.mainProgram = name; } ''
    install -Dm755 ${bridge}/bin/${name} $out/bin/${name}
  '';
  image = name: user: pkgs.dockerTools.buildLayeredImage {
    name = "ghcr.io/ectobase/${name}";
    tag = rev;
    # The controller makes its socket's directory in /tmp.
    extraCommands = "mkdir -m 1777 tmp";
    config = {
      Entrypoint = [ "${bin name}/bin/${name}" ];
      User = user;
    };
  };
in
lib.genAttrs binaries bin // {
  ectobase-provider-bridge = bridge;
  image-ectobase-bridge-controller = image "ectobase-bridge-controller" "65532:65532";
  # Root: taps and bridge ports.
  image-ectobase-bridge-node = image "ectobase-bridge-node" "0:0";
}

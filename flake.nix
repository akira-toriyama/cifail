{
  # cifail — `nix run github:akira-toriyama/cifail` or `nix profile install`.
  #
  # vendorHash pins the vendored go modules; when go.mod/go.sum change, set it
  # back to pkgs.lib.fakeHash, run `nix build`, and paste the hash nix prints
  # ("got: sha256-...").
  description = "Bounded, high-signal extractor of a GitHub Actions run's failing logs (for agents)";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (system:
      let
        pkgs = import nixpkgs { inherit system; };
        # Source/nix builds report a "dev" version identified by the commit;
        # tagged releases carry their real version via goreleaser (see
        # .goreleaser.yaml). Deriving the commit here avoids a hardcoded, stale
        # version string.
        version = "dev";
        rev = self.shortRev or self.dirtyShortRev or "unknown";
        v = "github.com/akira-toriyama/cifail/internal/version";
      in
      {
        # The Nix sandbox cannot download toolchains, so the builder's own go IS
        # the build toolchain, not go.mod's `toolchain` line. This names the minor
        # of that line because the default go of nixos-unstable is 1.27.4, whose
        # standard library has four vulnerabilities that govulncheck finds in
        # cifail. Return to pkgs.buildGoModule once flake.lock has a nixpkgs with
        # go 1.27.5 or later; nixpkgs removes go 1.26 when it reaches its EOL.
        packages.default = pkgs.buildGo126Module {
          pname = "cifail";
          inherit version;
          src = ./.;
          # go.sum sha256: 8443a862d2e8b05ac34298d963911aa22b0e54978185655078ae2e83346cfa51
          # vendor/modules.txt sha256: 7ea72dc9ad98bc0c91281d60effc7ef2549783d346b74bb5e63fc735c55cbb22
          vendorHash = "sha256-7K17JaXFsjf163g5PXCb5ng2gYdotnZ2IDKk8KFjNj0=";
          ldflags = [
            "-s" "-w"
            "-X ${v}.Version=${version}"
            "-X ${v}.Commit=${rev}"
          ];
          subPackages = [ "cmd/cifail" ];
          meta = with pkgs.lib; {
            description = "Bounded, high-signal extractor of a GitHub Actions run's failing logs";
            homepage = "https://github.com/akira-toriyama/cifail";
            license = licenses.mit;
            mainProgram = "cifail";
          };
        };

        apps.default = flake-utils.lib.mkApp {
          drv = self.packages.${system}.default;
          name = "cifail";
        };

        devShells.default = pkgs.mkShell {
          # The go that packages.default builds with, so govulncheck here reports
          # what it reports on that binary.
          packages = [ pkgs.go_1_26 pkgs.golangci-lint pkgs.goreleaser pkgs.git-cliff pkgs.govulncheck ];
        };
      });
}

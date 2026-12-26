args@{ pkgs, inputs, ... }:
{
  packages = [
    pkgs.git
    pkgs.go_1_26
    pkgs.pkg-config
    pkgs.python3
    pkgs.sqlite
  ]
  ++ pkgs.lib.optionals (!(args.goOnly or false)) [
    inputs.project-check.packages.${pkgs.stdenv.hostPlatform.system}.project-check
    pkgs.bashInteractive
    pkgs.coreutils
    pkgs.deadnix
    pkgs.govulncheck
    pkgs.jq
    pkgs.just
    pkgs.nix
    pkgs.nixfmt
    pkgs.prettier
    pkgs.ripgrep
    pkgs.shfmt
    pkgs.statix
    pkgs.zizmor
  ];
  env = {
    CGO_ENABLED = "1";
    GOTOOLCHAIN = "local";
    GOFLAGS = "-tags=libsqlite3";
  };
}

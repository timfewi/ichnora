{
  description = "Ichnora: local memory with provenance for coding agents";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/aa994752b26810444f71141fd14eb427c0748824";
    project-check = {
      url = "github:timfewi/project-check/c1fd5593d78961636e5dca0bf18e02a37cc19b38";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs =
    inputs@{
      self,
      nixpkgs,
      ...
    }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAllSystems = nixpkgs.lib.genAttrs systems;
      version = "0.26.1";
    in
    {
      packages = forAllSystems (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          ichnora = pkgs.callPackage ./nix/package.nix {
            buildGoModule = pkgs.buildGo126Module;
            inherit version;
            src = self;
          };
        in
        {
          inherit ichnora;
          default = ichnora;
          portable = pkgs.pkgsStatic.callPackage ./nix/package.nix {
            # Run the same native Go toolchain and link CGo against musl.
            buildGoModule = pkgs.pkgsStatic.buildGo126Module.override { go = pkgs.go_1_26; };
            inherit version;
            src = self;
            portable = true;
          };
        }
      );

      nixosModules.default = import ./nix/module.nix { inherit self; };

      # Skill name -> directory, for harness profiles that link agent skills.
      lib.skills.ichnora-memory = ./skills/ichnora-memory;

      checks = forAllSystems (
        system:
        {
          # Building it runs `go test` against the linked Nix SQLite.
          package = self.packages.${system}.ichnora;
          inherit (self.packages.${system}) portable;
          module-eval = import ./tests/module-eval.nix {
            inherit nixpkgs self;
            pkgs = nixpkgs.legacyPackages.${system};
          };
        }
        // nixpkgs.lib.optionalAttrs (system == "x86_64-linux") {
          module-vm = import ./tests/module-vm.nix {
            inherit self;
            pkgs = nixpkgs.legacyPackages.${system};
          };
        }
      );

      devShells = forAllSystems (
        system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          goPackages = [
            pkgs.git
            pkgs.go_1_26
            pkgs.pkg-config
            pkgs.python3
            pkgs.sqlite
          ];
          env = {
            CGO_ENABLED = "1";
            GOTOOLCHAIN = "local";
            GOFLAGS = "-tags=libsqlite3";
          };
        in
        {
          default = pkgs.mkShell {
            inherit env;
            packages = goPackages ++ [
              inputs.project-check.packages.${system}.project-check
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
            # Upstream's rust-tests output is the compiled core without the scanner.
            passthru.projectCheckCore = inputs.project-check.checks.${system}.rust-tests;
          };
          go = pkgs.mkShell {
            inherit env;
            packages = goPackages;
          };
        }
      );

      formatter = forAllSystems (system: nixpkgs.legacyPackages.${system}.nixfmt-tree);
    };
}

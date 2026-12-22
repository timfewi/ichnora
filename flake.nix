{
  description = "Ichnora: local memory with provenance for coding agents";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/aa994752b26810444f71141fd14eb427c0748824";
    project-check = {
      url = "github:timfewi/project-check/f0a319f3b3cc0b93371bc13f4e684dd2ada2ef73";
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
      version = "0.16.2";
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
          opencode-recall =
            let
              pkgs = nixpkgs.legacyPackages.${system};
            in
            pkgs.runCommand "ichnora-opencode-recall-check" { nativeBuildInputs = [ (import ./bun.nix pkgs) ]; }
              ''
                bun test ${./integrations/opencode}/index.test.js
                touch "$out"
              '';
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
        in
        {
          default = pkgs.mkShell (import ./devenv.nix { inherit pkgs inputs; });
        }
      );

      formatter = forAllSystems (system: nixpkgs.legacyPackages.${system}.nixfmt-tree);
    };
}

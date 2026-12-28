# Evaluate the NixOS module without building a system closure and run its
# activation epoch program on synthetic facts.
{
  pkgs,
  nixpkgs,
  self,
}:
let
  inherit (pkgs.stdenv.hostPlatform) system;
  inherit (nixpkgs) lib;
  mkConfig =
    extra:
    (lib.nixosSystem {
      inherit system;
      modules = [
        self.nixosModules.default
        {
          system.stateVersion = "26.05";
          users.users.alice.isNormalUser = true;
          services.ichnora = {
            enable = true;
            user = "alice";
            stateDir = "/home/alice/.local/state/ichnora";
            workspaceRoots = [ "/home/alice/code" ];
          }
          // extra;
        }
      ];
    }).config;
  plain = mkConfig { };
  withTabula = mkConfig { tools.tabula = "/run/current-system/sw/bin/tabula"; };
  pruned = mkConfig { pruneMissingProjects = true; };
  excluded = mkConfig { excludedProjects = [ "/home/alice/code/private" ]; };
  described = mkConfig {
    environmentDescriptor = {
      enable = true;
      systemIdentity = "fixture-host";
    };
  };
  disabled = mkConfig { enable = false; };
  custom = mkConfig {
    agentSocket = "/run/custom-memory/agent/reader.sock";
    adminSocket = "/run/custom-memory/admin/owner.sock";
  };
  stateSockets = mkConfig {
    agentSocket = "/home/alice/.local/state/ichnora/run/reader.sock";
    adminSocket = "/home/alice/.local/state/ichnora/run/owner.sock";
  };
  runtimeStateSockets = mkConfig {
    stateDir = "/run/private-state";
    agentSocket = "/run/private-state/sockets/reader.sock";
    adminSocket = "/run/private-state/sockets/owner.sock";
  };
  systemState = mkConfig { stateDir = "/var/lib/ichnora"; };
  invalidSockets = [
    (mkConfig { agentSocket = "/run/reader.sock"; })
    (mkConfig { adminSocket = "/run/ichnora/agent.sock"; })
    (mkConfig { agentSocket = "/run/ichnora/../shared/reader.sock"; })
    (mkConfig { agentSocket = "/home/alice/reader.sock"; })
    (mkConfig {
      stateDir = "/run/custom-memory/state";
      agentSocket = "/run/custom-memory/reader.sock";
      adminSocket = "/run/custom-memory/owner.sock";
    })
  ];
  assertionsHold =
    host:
    lib.all (
      entry: entry.assertion || !(lib.hasPrefix "services.ichnora" entry.message)
    ) host.assertions;
  onlyAgentSocketExported =
    host:
    host.environment.variables.ICHNORA_SOCKET or null
    == host.services.ichnora.generatedConfig.agent_socket
    && !(host.environment.variables ? ICHNORA_ADMIN_SOCKET);
  service = plain.systemd.services.ichnora;
  exec = service.serviceConfig.ExecStart;
  generated = plain.services.ichnora.generatedConfig;
  describedConfig = described.services.ichnora.generatedConfig;
  environmentUnit = described.systemd.services.ichnora-environment;
  environmentExec = environmentUnit.serviceConfig.ExecStart;
  environmentPublisher = lib.getExe (pkgs.callPackage ../nix/environment.nix { });
in
if
  service.serviceConfig.User == "alice"
  && !(service.serviceConfig ? Group)
  && service.serviceConfig.PrivateNetwork
  && service.serviceConfig.RestrictAddressFamilies == [ "AF_UNIX" ]
  && service.serviceConfig.ReadWritePaths == [ "/home/alice/.local/state/ichnora" ]
  && service.serviceConfig.RuntimeDirectory == [ "ichnora" ]
  && lib.elem "ichnora-state.service" service.requires
  && lib.elem "ichnora-state.service" service.after
  && plain.systemd.services.ichnora-state.serviceConfig.User == "alice"
  && plain.systemd.services.ichnora-state.serviceConfig.ReadWritePaths == [ "/home/alice" ]
  && !(systemState.systemd.services ? ichnora-state)
  && lib.elem "systemd-tmpfiles-setup.service" systemState.systemd.services.ichnora.after
  && lib.elem "d /var/lib/ichnora 0700 alice - - -" systemState.systemd.tmpfiles.rules
  && !(lib.any (rule: lib.hasInfix "/home/alice/.local" rule) plain.systemd.tmpfiles.rules)
  &&
    custom.systemd.services.ichnora.serviceConfig.RuntimeDirectory == [
      "custom-memory/agent"
      "custom-memory/admin"
    ]
  && stateSockets.systemd.services.ichnora.serviceConfig.RuntimeDirectory == [ ]
  && runtimeStateSockets.systemd.services.ichnora.serviceConfig.RuntimeDirectory == [ ]
  && assertionsHold plain
  && assertionsHold custom
  && assertionsHold stateSockets
  && assertionsHold runtimeStateSockets
  && lib.all (host: !(assertionsHold host)) invalidSockets
  && lib.hasInfix "\"serve\" \"--config\"" exec
  && generated.agent_socket == "/run/ichnora/agent.sock"
  && generated.admin_socket == "/run/ichnora/admin.sock"
  && generated.workspace_roots == [ "/home/alice/code" ]
  && !(generated ? excluded_projects)
  && excluded.services.ichnora.generatedConfig.excluded_projects == [ "/home/alice/code/private" ]
  && generated.tools == { }
  &&
    withTabula.services.ichnora.generatedConfig.tools == {
      tabula = "/run/current-system/sw/bin/tabula";
    }
  && !(generated ? prune_missing_projects)
  && pruned.services.ichnora.generatedConfig.prune_missing_projects
  && !(generated ? environment_descriptor)
  && !(plain.systemd.services ? ichnora-environment)
  && described.systemd.services ? ichnora-environment
  && describedConfig.environment_descriptor == "/run/ichnora-environment/environment.json"
  && lib.hasInfix (builtins.unsafeDiscardStringContext environmentPublisher) environmentExec
  && lib.hasInfix "/home/alice/.local/state/ichnora/environment.json" environmentExec
  && environmentUnit.serviceConfig.ReadWritePaths == [ "/home/alice/.local/state/ichnora" ]
  && lib.elem "ichnora-state.service" environmentUnit.after
  && !(disabled.systemd.services ? ichnora)
  && onlyAgentSocketExported plain
  && onlyAgentSocketExported custom
  && !(disabled.environment.variables ? ICHNORA_SOCKET)
  && !(disabled.environment.variables ? ICHNORA_ADMIN_SOCKET)
then
  pkgs.runCommand "ichnora-module-eval" { nativeBuildInputs = [ pkgs.jq ]; } ''
    bash ${./environment-epoch.sh} ${environmentPublisher}
    touch "$out"
  ''
else
  throw "services.ichnora did not evaluate as expected"

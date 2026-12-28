# NixOS module for the Ichnora memory service.
#
# The service owns the database and listens on two Unix sockets: the agent
# socket (reader and capture) and the admin socket (owner administration).
# Host policy (user, paths, resources) is supplied by
# the consumer. A fresh service has no enrolled projects and records nothing.
{ self }:
{
  config,
  lib,
  pkgs,
  utils,
  ...
}:
let
  cfg = config.services.ichnora;
  json = pkgs.formats.json { };
  descriptorPath = "/run/ichnora-environment/environment.json";
  environmentRecord = "${cfg.stateDir}/environment.json";
  environmentPublisher = pkgs.callPackage ./environment.nix { };
  settings = {
    state_dir = cfg.stateDir;
    agent_socket = cfg.agentSocket;
    admin_socket = cfg.adminSocket;
    workspace_roots = cfg.workspaceRoots;
    tools = lib.filterAttrs (_: v: v != null) {
      tabula = cfg.tools.tabula;
      agent_evidence = cfg.tools.agentEvidence;
      ast_index = cfg.tools.astIndex;
      ast_root = cfg.tools.astRoot;
    };
    inherit (cfg) limits;
  }
  // lib.optionalAttrs (cfg.excludedProjects != [ ]) { excluded_projects = cfg.excludedProjects; }
  // lib.optionalAttrs cfg.pruneMissingProjects { prune_missing_projects = true; }
  // lib.optionalAttrs cfg.environmentDescriptor.enable { environment_descriptor = descriptorPath; };
  configFile = json.generate "ichnora-config.json" settings;
  facts = json.generate "ichnora-environment-facts.json" {
    format = "ichnora.environment/1";
    system_identity = cfg.environmentDescriptor.systemIdentity;
    policy_baseline = cfg.environmentDescriptor.policyBaseline;
    harness_versions = cfg.environmentDescriptor.harnessVersions;
  };
  absolute = lib.types.strMatching "/.+";
  owner = {
    User = cfg.user;
  }
  // lib.optionalAttrs (cfg.group != null) { Group = cfg.group; };
  socketParents = lib.unique (
    map builtins.dirOf [
      cfg.agentSocket
      cfg.adminSocket
    ]
  );
  within = root: path: path == root || lib.hasPrefix "${root}/" path;
  normalized =
    path:
    lib.all (part: part != "" && part != "." && part != "..") (lib.tail (lib.splitString "/" path));
  runtimeSocketParents = lib.filter (
    parent: lib.hasPrefix "/run/" parent && !(within cfg.stateDir parent)
  ) socketParents;
  runtimeDirectories = map (lib.removePrefix "/run/") runtimeSocketParents;
  operatorHome = config.users.users.${cfg.user}.home or null;
  stateInHome = operatorHome != null && within operatorHome cfg.stateDir;
in
{
  imports = [
    (lib.mkRemovedOptionModule [ "services" "ichnora" "sessionSources" ]
      "Ichnora 0.10.0 removed native transcript ingestion; see \"Switch from native adapters\" in docs/operations.md."
    )
  ];

  options.services.ichnora = {
    enable = lib.mkEnableOption "the Ichnora memory service";

    package = lib.mkOption {
      type = lib.types.package;
      default =
        if self ? packages && self.packages ? ${pkgs.stdenv.hostPlatform.system} then
          self.packages.${pkgs.stdenv.hostPlatform.system}.default
        else
          throw "services.ichnora.package must be set when the flake package is unavailable";
      defaultText = lib.literalExpression "self.packages.\${system}.default";
      description = "The Ichnora package to run.";
    };

    user = lib.mkOption {
      type = lib.types.str;
      description = ''
        Operator account the service runs as. Clients must run as the same
        user: the service accepts only peers with its own UID.
      '';
    };

    group = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      description = "Group of the service; null uses the user's primary group.";
    };

    stateDir = lib.mkOption {
      type = absolute;
      example = "/home/alice/.local/state/ichnora";
      description = ''
        Private state directory (database, WAL, secret). It is created with mode
        0700 and must lie outside source trees and the Nix store.
      '';
    };

    agentSocket = lib.mkOption {
      type = absolute;
      default = "/run/ichnora/agent.sock";
      description = ''
        Socket granting reader and capture roles to agents. Its parent must be
        a dedicated private directory below /run or inside stateDir. The module
        creates runtime socket directories with mode 0700 and the service owner.
      '';
    };

    adminSocket = lib.mkOption {
      type = absolute;
      default = "/run/ichnora/admin.sock";
      description = ''
        Socket that additionally grants owner administration. Sessions do not
        receive its path. Pass it to an admin command with --admin-socket or
        ICHNORA_ADMIN_SOCKET. Every process with the service UID can still
        open it, so do not project it into agent sandboxes. Its parent follows
        the same private-directory requirements as agentSocket; do not use a
        shared runtime directory.
      '';
    };

    workspaceRoots = lib.mkOption {
      type = lib.types.listOf absolute;
      default = [ ];
      description = ''
        Directories below which Git checkouts get project memory on first use.
        These roots are not scanned for memory or transcripts.
      '';
    };

    excludedProjects = lib.mkOption {
      type = lib.types.listOf absolute;
      default = [ ];
      example = [ "/home/alice/code/private" ];
      description = "Checkout paths or directory trees to exclude from project scope and prompt recall.";
    };

    pruneMissingProjects = lib.mkEnableOption "reversible quarantine of active projects whose registered roots are all missing beneath an available workspace. It never deletes memory. The owner can suspend it at runtime with `ichnora cleanup pause`";

    tools = {
      tabula = lib.mkOption {
        type = lib.types.nullOr absolute;
        default = null;
        description = "Absolute path of the tabula executable, or null.";
      };
      agentEvidence = lib.mkOption {
        type = lib.types.nullOr absolute;
        default = null;
        description = "Absolute path of the agent-evidence executable, or null.";
      };
      astIndex = lib.mkOption {
        type = lib.types.nullOr absolute;
        default = null;
        description = "Absolute path of the ast-index executable, or null.";
      };
      astRoot = lib.mkOption {
        type = lib.types.nullOr absolute;
        default = null;
        description = "Root declared to the AST Index service; other paths are not passed to it.";
      };
    };

    limits = lib.mkOption {
      inherit (json) type;
      default = { };
      example = {
        max_db_bytes = 536870912;
      };
      description = "Overrides of the documented limits (docs/contract.md).";
    };

    generatedConfig = lib.mkOption {
      inherit (json) type;
      internal = true;
      readOnly = true;
      default = settings;
      description = "The service configuration as generated from these options.";
    };

    readOnlyPaths = lib.mkOption {
      type = lib.types.listOf absolute;
      default = [ ];
      description = ''
        Additional paths the service may read under ProtectHome=read-only.
        Workspace roots are readable already.
      '';
    };

    environmentDescriptor = {
      enable = lib.mkEnableOption ''
        a host environment descriptor. A oneshot unit publishes the declared
        facts with a random activation epoch. The epoch survives restarts and
        reboots through environment.json in stateDir. It changes with the
        facts or when that record is missing or invalid. Only declared facts
        count, so declare every version that remembered findings rely on'';
      systemIdentity = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "Non-secret system identity label. Use a distinct value per machine.";
      };
      policyBaseline = lib.mkOption {
        type = lib.types.str;
        default = "";
        description = "Non-secret label of the declarative policy baseline.";
      };
      harnessVersions = lib.mkOption {
        type = lib.types.attrsOf lib.types.str;
        default = { };
        description = "Declared harness versions.";
      };
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = cfg.agentSocket != cfg.adminSocket;
        message = "services.ichnora agentSocket and adminSocket must be different paths";
      }
      {
        assertion = lib.all normalized [
          cfg.stateDir
          cfg.agentSocket
          cfg.adminSocket
        ];
        message = "services.ichnora state and socket paths must not contain empty, '.' or '..' components";
      }
      {
        assertion = lib.all (
          parent: within cfg.stateDir parent || lib.hasPrefix "/run/" parent
        ) socketParents;
        message = "services.ichnora socket parents must be dedicated directories below /run or inside stateDir";
      }
      {
        assertion = lib.all (parent: !(within parent cfg.stateDir)) runtimeSocketParents;
        message = "services.ichnora stateDir must not lie inside a managed runtime socket directory";
      }
    ];
    environment.systemPackages = [ cfg.package ];
    # Plain CLI calls must reach the configured service, including when the
    # host overrides the default path. Admin commands name their socket.
    environment.variables.ICHNORA_SOCKET = cfg.agentSocket;

    systemd = {
      # Root tmpfiles cannot safely create implicit parents below a user-owned
      # home. Prepare those as the operator, before the main mount namespace.
      tmpfiles.rules = lib.optionals (!stateInHome) [
        "d ${cfg.stateDir} 0700 ${cfg.user} ${if cfg.group == null then "-" else cfg.group} - -"
      ];

      services = {
        ichnora = {
          description = "Ichnora memory service";
          wantedBy = [ "multi-user.target" ];
          after = [
            "systemd-tmpfiles-setup.service"
          ]
          ++ lib.optional stateInHome "ichnora-state.service"
          ++ lib.optional cfg.environmentDescriptor.enable "ichnora-environment.service";
          requires = lib.optional stateInHome "ichnora-state.service";
          wants = lib.optional cfg.environmentDescriptor.enable "ichnora-environment.service";
          serviceConfig = owner // {
            Type = "simple";
            ExecStart = utils.escapeSystemdExecArgs [
              (lib.getExe cfg.package)
              "serve"
              "--config"
              "${configFile}"
            ];
            RuntimeDirectory = runtimeDirectories;
            RuntimeDirectoryMode = "0700";
            UMask = "0077";
            Restart = "on-failure";
            RestartSec = 2;
            NoNewPrivileges = true;
            PrivateTmp = true;
            PrivateNetwork = true;
            ProtectSystem = "strict";
            ProtectHome = "read-only";
            ProtectKernelTunables = true;
            ProtectControlGroups = true;
            RestrictAddressFamilies = [ "AF_UNIX" ];
            RestrictNamespaces = true;
            LockPersonality = true;
            ReadWritePaths = [ cfg.stateDir ];
            ReadOnlyPaths = cfg.readOnlyPaths;
          };
        };

        ichnora-state = lib.mkIf stateInHome {
          description = "Prepare the Ichnora state directory as its owner";
          before = [ "ichnora.service" ];
          partOf = [ "ichnora.service" ];
          serviceConfig = owner // {
            Type = "oneshot";
            RemainAfterExit = true;
            ExecStart = utils.escapeSystemdExecArgs [
              "${pkgs.coreutils}/bin/install"
              "-d"
              "-m0700"
              "--"
              cfg.stateDir
            ];
            UMask = "0077";
            NoNewPrivileges = true;
            PrivateTmp = true;
            PrivateNetwork = true;
            ProtectSystem = "strict";
            ReadWritePaths = [ operatorHome ];
            RestrictAddressFamilies = [ "AF_UNIX" ];
          };
        };

        ichnora-environment = lib.mkIf cfg.environmentDescriptor.enable {
          description = "Write the Ichnora host environment descriptor";
          wantedBy = [ "multi-user.target" ];
          after = [
            "systemd-tmpfiles-setup.service"
          ]
          ++ lib.optional stateInHome "ichnora-state.service";
          wants = lib.optional stateInHome "ichnora-state.service";
          # A new epoch only when the declared facts change; never derived from a
          # generation number or flake revision.
          restartTriggers = [ facts ];
          serviceConfig = owner // {
            Type = "oneshot";
            RemainAfterExit = true;
            ExecStart = utils.escapeSystemdExecArgs [
              (lib.getExe environmentPublisher)
              "${facts}"
              environmentRecord
              descriptorPath
            ];
            RuntimeDirectory = "ichnora-environment";
            RuntimeDirectoryMode = "0700";
            UMask = "0077";
            NoNewPrivileges = true;
            PrivateTmp = true;
            PrivateNetwork = true;
            ProtectSystem = "strict";
            ReadWritePaths = [ cfg.stateDir ];
            RestrictAddressFamilies = [ "AF_UNIX" ];
          };
        };
      };
    };
  };
}

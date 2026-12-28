# Exercise the systemd sandbox, socket ownership, owner access and activation
# epoch in an isolated VM.
{ pkgs, self }:
let
  inherit (pkgs) lib;
in
pkgs.testers.runNixOSTest {
  name = "ichnora-module-runtime";

  nodes.machine = {
    imports = [ self.nixosModules.default ];
    users.users.alice.isNormalUser = true;
    users.users.bob.isNormalUser = true;
    services.ichnora = {
      enable = true;
      user = "alice";
      stateDir = "/home/alice/.local/state/ichnora";
      workspaceRoots = [ "/home/alice/code" ];
      agentSocket = "/run/custom-memory/agent/reader.sock";
      adminSocket = "/run/custom-memory/admin/owner.sock";
      environmentDescriptor = {
        enable = true;
        systemIdentity = "fixture-host";
        harnessVersions.fixture = "1";
      };
    };
    system.switch.enable = true;
    specialisation.changed-facts.configuration.services.ichnora.environmentDescriptor.harnessVersions.fixture =
      lib.mkForce "2";
    systemd.tmpfiles.rules = [
      "d /home/alice/code 0750 alice users - -"
      "d /home/alice/code/example 0750 alice users - -"
    ];
    environment.systemPackages = [ pkgs.git ];
  };

  testScript = ''
    import json
    import shlex

    agent_socket = "/run/custom-memory/agent/reader.sock"
    admin_socket = "/run/custom-memory/admin/owner.sock"

    start_all()
    machine.wait_for_unit("ichnora.service")

    def client(command):
        script = "cd /home/alice/code/example && " + command
        return machine.succeed("su - alice -c " + shlex.quote(script))

    machine.wait_until_succeeds("test -S /run/custom-memory/agent/reader.sock && test -S /run/custom-memory/admin/owner.sock")
    assert machine.succeed("stat -c '%U:%a' /home/alice/.local/state/ichnora").strip() == "alice:700"
    assert machine.succeed("stat -c '%U' /home/alice/.local").strip() == "alice"
    assert machine.succeed("stat -c '%U' /home/alice/.local/state").strip() == "alice"
    for directory in ["/run/custom-memory/agent", "/run/custom-memory/admin"]:
        assert machine.succeed("stat -c '%U:%a' " + directory).strip() == "alice:700"
    for socket in ["/run/custom-memory/agent/reader.sock", "/run/custom-memory/admin/owner.sock"]:
        machine.wait_until_succeeds("test -S " + socket)
        assert machine.succeed("stat -c '%U:%a' " + socket).strip() == "alice:600"
        machine.fail("su - bob -c " + shlex.quote("test -r " + socket))

    client("git init -q")
    assert client('printf %s "$ICHNORA_SOCKET"') == "/run/custom-memory/agent/reader.sock"
    assert client('printf %s "''${ICHNORA_ADMIN_SOCKET-unset}"') == "unset"
    machine.fail("grep -q ICHNORA_ADMIN_SOCKET /etc/set-environment")
    status = json.loads(client("ichnora status"))
    assert status["ok"] and status["result"]["scope"]["project"] == "example", status
    service = status["result"]["service"]
    assert client("ichnora version").strip() == service["version"] + " " + service["contract"]
    assert service["schema"] >= 9 and not any(status["result"]["evidence_tools"].values()), status
    client("printf original > source.txt")
    ref = {"kind": "file", "path": "source.txt"}
    payload = json.dumps({"claims": [{"kind": "decision", "title": "Runtime fixture decision", "support": [ref], "depends": [ref]}]})
    captured = json.loads(client("printf %s " + shlex.quote(payload) + " | ichnora capture"))
    assert captured["ok"], captured
    claim_id = captured["result"]["ids"][0]

    def assert_memory(expected):
        evidence = json.loads(client("ichnora evidence " + shlex.quote(claim_id)))
        assert evidence["ok"] and evidence["result"]["applicability"] == expected, evidence
        assert evidence["result"]["independent_observations"] == 1, evidence
        view = "working" if expected == "current" else "review"
        result = json.loads(client("ichnora search runtime --kind decision --view " + view))
        assert result["ok"], result
        assert claim_id in [item["id"] for item in result["result"]["items"]], result
        working = json.loads(client("ichnora search runtime --kind decision"))
        assert working["ok"] and working["result"]["complete"], working
        active = expected == "current"
        assert working["result"]["totals"].get("working", 0) == int(active), working
        assert (claim_id in [item["id"] for item in working["result"]["items"]]) == active, working

    assert_memory("current")
    machine.succeed("systemctl restart ichnora.service")
    machine.wait_for_unit("ichnora.service")
    machine.wait_until_succeeds("test -S /run/custom-memory/agent/reader.sock")
    assert_memory("current")
    client("printf changed > source.txt")
    assert_memory("stale")
    machine.succeed("systemctl restart ichnora.service")
    machine.wait_for_unit("ichnora.service")
    machine.wait_until_succeeds("test -S /run/custom-memory/agent/reader.sock")
    assert_memory("stale")

    def project_names(command):
        listed = json.loads(client(command))
        assert listed["ok"], listed
        return [project["name"] for project in listed["result"]]

    assert '"ok":true' not in client("! ichnora projects 2>&1")
    assert project_names("ichnora projects --admin-socket " + admin_socket) == ["example"]
    assert project_names("ICHNORA_ADMIN_SOCKET=" + admin_socket + " ichnora projects") == ["example"]

    foreign_calls = ["ichnora projects --admin-socket " + admin_socket, "ichnora status --socket " + agent_socket]
    for command in foreign_calls:
        output = machine.fail("su - bob -c " + shlex.quote(command))
        assert json.loads(output)["error"]["code"] == "service_unavailable", output
        output = machine.fail("cd /home/alice/code/example && " + command)
        assert json.loads(output)["error"]["code"] == "forbidden", output

    record = "/home/alice/.local/state/ichnora/environment.json"

    def wait_for_service():
        machine.wait_for_unit("ichnora-environment.service")
        machine.wait_for_unit("ichnora.service")
        machine.wait_until_succeeds("test -S " + agent_socket + " && test -S " + admin_socket)

    def reboot():
        machine.shutdown()
        machine.start()
        wait_for_service()

    def epochs():
        result = json.loads(client("ichnora status"))["result"]
        return result["environment"]["epoch"], result["service"]["restore_epoch"]

    def capture_host_finding():
        claim = {
            "kind": "observation",
            "title": "Runtime host finding",
            "support": [{"kind": "external", "locator": "synthetic fixture"}],
            "depends": [{"kind": "environment"}],
        }
        payload = json.dumps({"claims": [claim]})
        return json.loads(client("printf %s " + shlex.quote(payload) + " | ichnora capture || true"))

    def applicability(claim):
        return json.loads(client("ichnora evidence " + shlex.quote(claim)))["result"]["applicability"]

    wait_for_service()
    first, restore_epoch = epochs()
    assert machine.succeed("stat -c '%U:%a' " + record).strip() == "alice:600"
    descriptor = json.loads(client("ichnora environment --admin-socket " + admin_socket))["result"]["descriptor"]
    assert descriptor == {
        "format": "ichnora.environment/1",
        "system_identity": "fixture-host",
        "harness_versions": {"fixture": "1"},
        "activation_epoch": first,
    }, descriptor
    host_finding = capture_host_finding()["result"]["ids"][0]

    with subtest("Unchanged facts keep the epoch"):
        machine.succeed("systemctl restart ichnora.service")
        wait_for_service()
        assert epochs() == (first, restore_epoch)
        machine.succeed("systemctl restart ichnora-environment.service")
        assert epochs() == (first, restore_epoch)
        reboot()
        assert epochs() == (first, restore_epoch)
        assert applicability(host_finding) == "current"

    with subtest("Changed facts and a return to earlier facts start new epochs"):
        machine.succeed("/run/current-system/specialisation/changed-facts/bin/switch-to-configuration test")
        wait_for_service()
        second, unchanged = epochs()
        assert second != first and unchanged == restore_epoch
        assert applicability(host_finding) == "stale"
        reboot()
        third, unchanged = epochs()
        assert third not in (first, second) and unchanged == restore_epoch
        assert applicability(host_finding) == "stale"

    with subtest("An explicit reset starts a new epoch"):
        client("rm " + record)
        machine.succeed("systemctl restart ichnora-environment.service")
        fourth, unchanged = epochs()
        assert fourth not in (first, second, third) and unchanged == restore_epoch

    with subtest("An error withdraws the descriptor and keeps the service running"):
        host_finding = capture_host_finding()["result"]["ids"][0]
        client("rm " + record + " && mkdir " + record)
        machine.fail("systemctl restart ichnora-environment.service")
        machine.succeed("systemctl is-active ichnora.service")
        assert epochs() == (None, restore_epoch)
        assert applicability(host_finding) == "unknown"
        assert not capture_host_finding()["ok"]
        client("rmdir " + record)
        machine.succeed("systemctl start ichnora-environment.service")
        fifth, unchanged = epochs()
        assert fifth not in (first, second, third, fourth) and unchanged == restore_epoch

    with subtest("A database restore leaves the activation epoch alone"):
        backup = "/home/alice/.local/state/ichnora/backup.db"
        assert json.loads(client("ichnora backup " + backup + " --admin-socket " + admin_socket))["ok"]
        config = machine.succeed("systemctl cat ichnora.service | grep -o '/nix/store/[^\" ]*-ichnora-config.json'").strip()
        machine.succeed("systemctl stop ichnora.service")
        client("ichnora restore --config " + config + " " + backup)
        machine.succeed("systemctl start ichnora.service")
        wait_for_service()
        activation, replaced = epochs()
        assert activation == fifth and replaced != restore_epoch

    machine.succeed("systemctl stop ichnora.service")
    machine.succeed("mv /home/alice/.local/state/ichnora /home/alice/.local/state/ichnora.saved")
    machine.succeed("systemctl start ichnora.service")
    machine.wait_until_succeeds("test -S /run/custom-memory/agent/reader.sock && test -S /run/custom-memory/admin/owner.sock")
    assert machine.succeed("stat -c '%U:%a' /home/alice/.local/state/ichnora").strip() == "alice:700"

    restricted = client("ICHNORA_ADMIN_SOCKET=$ICHNORA_SOCKET ichnora projects || test $? -eq 4")
    assert json.loads(restricted)["error"]["code"] == "forbidden", restricted
    assert machine.succeed("systemctl show ichnora -p ProtectSystem --value").strip() == "strict"
    assert machine.succeed("systemctl show ichnora -p PrivateNetwork --value").strip() == "yes"
  '';
}

# Exercise the actual systemd sandbox and socket ownership in an isolated VM.
{ pkgs, self }:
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
    };
    systemd.tmpfiles.rules = [
      "d /home/alice/code 0750 alice users - -"
      "d /home/alice/code/example 0750 alice users - -"
    ];
    environment.systemPackages = [ pkgs.git ];
  };

  testScript = ''
    import json
    import shlex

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
    assert client('printf %s "$ICHNORA_ADMIN_SOCKET"') == "/run/custom-memory/admin/owner.sock"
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

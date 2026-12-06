# The single `ichnora` executable linked against the pinned Nix SQLite.
{
  lib,
  buildGoModule,
  gitMinimal,
  pkg-config,
  sqlite,
  src,
  version,
}:
buildGoModule {
  pname = "ichnora";
  inherit version src;
  # NAR hash of `go mod vendor` for go.sum (computed with `nix hash path
  # vendor`); recompute after dependency changes.
  vendorHash = "sha256-8gMQJJUk56OsEOlMbpviLeaEUVxgiPPBwRdaAaA/xt8=";
  subPackages = [ "cmd/ichnora" ];
  tags = [ "libsqlite3" ];
  env.CGO_ENABLED = "1";
  nativeBuildInputs = [ pkg-config ];
  nativeCheckInputs = [ gitMinimal ];
  buildInputs = [ sqlite ];
  ldflags = [
    "-s"
    "-w"
    "-X main.version=${version}"
  ];
  postInstall = ''
    install -Dm0644 -t "$out/share/doc/ichnora" LICENSE THIRD_PARTY_NOTICES.txt
    install -Dm0644 -t "$out/share/doc/ichnora/LICENSES" LICENSES/*.txt
    install -Dm0644 -t "$out/share/ichnora/opencode" integrations/opencode/index.js
  '';
  meta = {
    description = "Local memory with provenance for coding agents";
    homepage = "https://github.com/timfewi/ichnora";
    license = lib.licenses.asl20;
    mainProgram = "ichnora";
    platforms = lib.platforms.linux;
  };
}

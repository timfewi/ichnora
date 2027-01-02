# The single `ichnora` executable linked against the pinned Nix SQLite.
{
  lib,
  buildGoModule,
  gitMinimal,
  pkg-config,
  sqlite,
  src,
  stdenv,
  version,
  zlib,
  portable ? false,
}:
buildGoModule {
  pname = "ichnora";
  inherit version src;
  # NAR hash of `go mod vendor` for go.sum (computed with `nix hash path
  # vendor`); recompute after dependency changes.
  vendorHash = "sha256-5WLv+uAGt4PEYBSLMomZXXgfukG4AB1dXBUnN4HB0cU=";
  subPackages = [ "cmd/ichnora" ];
  # Build the executable and run tests in every Go package, including tests/integration.
  preCheck = ''
    subPackages="..."
  '';
  tags = [
    "libsqlite3"
  ]
  ++ lib.optionals portable [
    "netgo"
    "osusergo"
    "sqlite_omit_load_extension"
  ];
  env.CGO_ENABLED = "1";
  nativeBuildInputs = [ pkg-config ];
  nativeCheckInputs = [ gitMinimal ];
  buildInputs = [ sqlite ];
  ldflags = [
    "-s"
    "-w"
  ]
  ++ lib.optionals portable [
    "-linkmode=external"
    "-extldflags=-static"
  ];
  dontPatchELF = portable;
  postInstall = ''
    install -Dm0644 -t "$out/share/doc/ichnora" LICENSE THIRD_PARTY_NOTICES.txt
    install -Dm0644 -t "$out/share/doc/ichnora/LICENSES" LICENSES/*.txt
  ''
  + lib.optionalString portable ''
    licenses="$out/share/doc/ichnora/LICENSES"
    tar -xOf ${stdenv.cc.libc.src} --wildcards --no-wildcards-match-slash '*/COPYRIGHT' > "$licenses/musl-COPYRIGHT.txt"
    tar -xOf ${zlib.src} --wildcards --no-wildcards-match-slash '*/LICENSE' > "$licenses/zlib-LICENSE.txt"
    tar -xf ${stdenv.cc.cc.src} --strip-components=1 --wildcards --no-wildcards-match-slash '*/COPYING3' '*/COPYING.RUNTIME'
    install -m0644 COPYING3 "$licenses/GCC-COPYING3.txt"
    install -m0644 COPYING.RUNTIME "$licenses/GCC-COPYING.RUNTIME.txt"
    # A portable executable must need neither an ELF interpreter nor
    # a shared library, even when tested on the build host.
    "$READELF" -l -d "$out/bin/ichnora" > "$TMPDIR/elf.txt"
    if grep -Eq 'INTERP|NEEDED' "$TMPDIR/elf.txt"; then
      echo "portable executable has a dynamic dependency" >&2
      exit 1
    fi
  '';
  meta = {
    description = "Local memory with provenance for coding agents";
    homepage = "https://github.com/timfewi/ichnora";
    license = lib.licenses.asl20;
    mainProgram = "ichnora";
    platforms = lib.platforms.linux;
  };
}

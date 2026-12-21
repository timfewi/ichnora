pkgs:
let
  version = "1.5.0";
  release =
    {
      x86_64-linux = {
        name = "linux-x64-baseline";
        sha256 = "95e57eecbe15d4570b0353bad0e9eee33656c8a4e533aee867781adbe2da701d";
      };
      aarch64-linux = {
        name = "linux-aarch64";
        sha256 = "24f0230bcb70747cf48920197a22ba4e057d67636381a3a764b6a77f7062f159";
      };
      x86_64-darwin = {
        name = "darwin-x64";
        sha256 = "02fc11bf84ae4fc0ff8b63e744f4e25599a277109e144f65b0e2f491bc9e29d5";
      };
      aarch64-darwin = {
        name = "darwin-aarch64";
        sha256 = "f194c2c97c18cf3b1e55b5be86bcc6f31d8fb614e196da266986df44027e6e67";
      };
    }
    .${pkgs.stdenv.hostPlatform.system};
in
if pkgs.lib.versionAtLeast pkgs.bun.version version then
  pkgs.bun
else
  pkgs.bun.overrideAttrs {
    inherit version;
    src = pkgs.fetchurl {
      url = "https://github.com/oven-sh/bun/releases/download/bun-v${version}/bun-${release.name}.zip";
      inherit (release) sha256;
    };
  }

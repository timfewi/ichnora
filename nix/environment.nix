# Publish declared host facts with an activation epoch that survives restarts.
#
# Usage: ichnora-environment FACTS RECORD DESCRIPTOR
#
# RECORD is the last published descriptor on persistent private storage. Its
# epoch is reused only while RECORD is exactly FACTS plus a valid epoch.
# Otherwise RECORD is retired before its replacement is written, so an
# interrupted change cannot bring an earlier epoch back. RECORD is durable
# before DESCRIPTOR appears. Any error leaves no DESCRIPTOR, and the service
# then reports unknown host applicability.
{
  writeShellApplication,
  coreutils,
  jq,
}:
writeShellApplication {
  name = "ichnora-environment";
  runtimeInputs = [
    coreutils
    jq
  ];
  text = ''
    facts=$1
    record=$2
    descriptor=$3
    uuid='^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$'

    render() {
      jq --compact-output --sort-keys --arg epoch "$1" '. + {activation_epoch: $epoch}' "$facts"
    }

    replace() {
      local target=$1 content=$2
      rm -f -- "$target.tmp"
      printf '%s\n' "$content" >"$target.tmp"
      sync -- "$target.tmp"
      mv -T -- "$target.tmp" "$target"
      sync -- "$(dirname -- "$target")"
    }

    rm -f -- "$descriptor"

    epoch=
    if [[ -f $record && ! -L $record ]]; then
      previous=$(cat -- "$record")
      candidate=$(jq --raw-output '.activation_epoch' <<<"$previous") || candidate=
      if [[ $candidate =~ $uuid ]]; then
        expected=$(render "$candidate")
        if [[ $previous == "$expected" ]]; then
          epoch=$candidate
        fi
      fi
    fi

    if [[ -n $epoch ]]; then
      content=$(render "$epoch")
      echo "kept the recorded activation epoch"
    else
      epoch=$(cat /proc/sys/kernel/random/uuid)
      content=$(render "$epoch")
      rm -f -- "$record"
      sync -- "$(dirname -- "$record")"
      replace "$record" "$content"
      echo "started a new activation epoch without a matching record"
    fi
    replace "$descriptor" "$content"
  '';
}

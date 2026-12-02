#!/bin/sh
# The FAT fixtures of the update check (openccu-lite task 531): boot partitions as genimage makes
# them (mkfs.fat, the files copied in with mtools), from which occulited reads the VERSION file
# without mounting anything. Run in an empty directory with dosfstools, mtools and gzip; writes
# fat12.img.gz, fat16.img.gz, fat32.img.gz and fat32-deep.img.gz. The files are committed.
#
#   fat12/fat16/fat32   VERSION among other files, some with long names, a directory before it
#   fat32-deep          as fat32, but the root directory is filled until VERSION's entry lies in
#                       its second cluster (the chain is followed through the FAT)
set -eu
version() { printf 'VERSION=3.89.14\nPRODUCT=rpi3\nPLATFORM=rpi3\nVARIANT=lite\nLITE=2.1.0-rc.1\n' >VERSION; }
fill() { # <image> [number of files before VERSION]
  img=$1; n=${2:-3}
  mmd -i "$img" ::overlays
  i=0
  while [ "$i" -lt "$n" ]; do
    printf 'file %d\n' "$i" >f.txt
    mcopy -i "$img" f.txt "::a-long-file-name-number-$i.dtb"
    i=$((i + 1))
  done
  head -c 70000 /dev/zero | tr '\0' 'k' >kernel.bin
  mcopy -i "$img" kernel.bin ::kernel.bin
  version; mcopy -i "$img" VERSION ::VERSION
  mcopy -i "$img" f.txt ::overlays/inside.txt
  mcopy -i "$img" f.txt ::config.txt
}
mk() { # <name> <MiB> <mkfs options...>
  name=$1; mib=$2; shift 2
  : >"$name.img"; truncate -s "${mib}M" "$name.img"
  mkfs.fat "$@" -n bootfs "$name.img" >/dev/null
}
mk fat12 4 -F 12; fill fat12.img
mk fat16 16 -F 16; fill fat16.img
mk fat32 64 -F 32; fill fat32.img
mk fat32-deep 64 -F 32 -s 1; fill fat32-deep.img 40
for f in fat12 fat16 fat32 fat32-deep; do gzip -9 -n "$f.img"; done
for f in f.txt kernel.bin VERSION; do unlink "$f"; done

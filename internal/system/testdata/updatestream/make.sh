#!/bin/sh
# The fixtures of the "installed from the archive or unpacked?" decision (openccu-lite task 530):
# tiny zips of every shape the decision knows, and verdicts.txt with what both implementations
# must say about each - occulited's zipStream (TestZipStreamFixtures) and the recovery's
# zip_stream_probe (the fork's scripts/testcases/lite-fwinstall-stream-test.sh, which reads this
# directory from the occulited it pins).
#
#   <zip> yes <member> <boot start> <boot size> <rootfs start> <rootfs size>     bytes
#   <zip> no
#
# Run it in an empty directory with sfdisk (fdisk), zip and coreutils; it writes the zips there.
# verdicts.txt is written by hand (or by running the recovery's function over the zips). The
# files are committed; change them only together with verdicts.txt and both implementations.
set -eu
MiB=1048576
tiny() { : >"$1"; truncate -s $(( ${3:-3} * MiB )) "$1"; printf 'label: dos\nlabel-id: 0xdeedbeef\n%b' "$2" | sfdisk -q "$1" >/dev/null 2>&1 || true; }
z() { out=$1; shift; TZ=UTC zip -q -X "$out" "$@"; }
img() { tiny a.img "$1" "${2:-3}"; sha256sum a.img >a.img.sha256; }
echo de >EULA.de; echo en >EULA.en

# the release's shape: genimage puts the boot partition at sector 1
img 'start=1,size=2048,type=c,bootable\nstart=2049,size=2048,type=83\n'
z release.zip a.img a.img.sha256 EULA.de EULA.en
z nosum.zip a.img EULA.de EULA.en
cp a.img b.img; sha256sum b.img >b.img.sha256
z twoimages.zip a.img a.img.sha256 b.img b.img.sha256
cp a.img.sha256 keep.sha256
echo "not a checksum" >a.img.sha256; z badsumfile.zip a.img a.img.sha256
: >a.img.sha256; z emptysumfile.zip a.img a.img.sha256
tr 'a-f' 'A-F' <keep.sha256 >a.img.sha256; z uppersum.zip a.img a.img.sha256
cp keep.sha256 a.img.sha256
mkdir -p sub; cp a.img "sub/my image.img"; ( cd sub && sha256sum "my image.img" >"my image.img.sha256" && TZ=UTC zip -q -X ../spacemember.zip "my image.img" "my image.img.sha256" )
mkdir -p dir; cp a.img dir/a.img; ( cd dir && sha256sum a.img >a.img.sha256 ); z subdir.zip dir/a.img dir/a.img.sha256
# partitions at MiB boundaries
img 'start=2048,size=2048,type=c,bootable\nstart=4096,size=2048,type=83\n'; z aligned.zip a.img a.img.sha256
# a gap between the two
img 'start=1,size=2048,type=c\nstart=4096,size=2048,type=83\n' 4; z gap.zip a.img a.img.sha256
# FAT16 (0x0e) and FAT32 CHS (0x0b) count as FAT
img 'start=1,size=2048,type=e\nstart=2049,size=2048,type=83\n'; z fat0e.zip a.img a.img.sha256
img 'start=1,size=2048,type=b\nstart=2049,size=2048,type=83\n'; z fat0b.zip a.img a.img.sha256
# the tables that are not the release's
img 'start=1,size=6143,type=ee\n'; z gpt.zip a.img a.img.sha256
img 'start=1,size=2048,type=83\nstart=2049,size=2048,type=83\n'; z linuxfirst.zip a.img a.img.sha256
img 'start=1,size=2048,type=c\nstart=2049,size=2048,type=c\n'; z fatsecond.zip a.img a.img.sha256
img 'start=1,size=2048,type=c\nstart=2049,size=2047,type=83\n'; z oddrootsize.zip a.img a.img.sha256
img 'start=1,size=2047,type=c\nstart=2048,size=2048,type=83\n'; z oddbootsize.zip a.img a.img.sha256
img 'start=1,size=2048,type=c\n'; z onepartition.zip a.img a.img.sha256
tiny a.img 'start=1,size=2048,type=c\nstart=2049,size=6144,type=83\n' 5; truncate -s 3M a.img; sha256sum a.img >a.img.sha256; z beyond.zip a.img a.img.sha256
truncate -s 3M a.img; dd if=/dev/zero of=a.img bs=512 count=1 conv=notrunc status=none; sha256sum a.img >a.img.sha256; z notable.zip a.img a.img.sha256
head -c 300 /dev/zero | tr '\0' 'x' >a.img; sha256sum a.img >a.img.sha256; z shortimage.zip a.img a.img.sha256
head -c 5000 /dev/zero | tr '\0' 'z' >notazip.zip
# the working files; the zips stay
for f in a.img b.img a.img.sha256 b.img.sha256 keep.sha256 EULA.de EULA.en "sub/my image.img" "sub/my image.img.sha256" dir/a.img dir/a.img.sha256; do unlink "$f"; done
rmdir sub dir

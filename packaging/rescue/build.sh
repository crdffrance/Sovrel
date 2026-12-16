#!/bin/bash
# Run only in an empty disposable Debian Bookworm container. Inputs in /src and /out.
set -euo pipefail
umask 022
test -f /out/sovrel
test ! -e /out/sovrel-rescue.img
test -f /src/init
if [[ $(dpkg --print-architecture) != amd64 ]]; then dpkg --add-architecture amd64; fi
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends grub-common grub2-common mtools kmod cpio gzip dosfstools fdisk
cd "$(mktemp -d)"
kernel=$(apt-cache depends linux-image-amd64:amd64 | awk '/Depends: linux-image-.*-amd64/ {print $2; exit}')
test -n "$kernel"
apt-get download busybox-static:amd64 grub-efi-amd64-bin:amd64 "$kernel"
for deb in *.deb; do dpkg-deb -x "$deb" packages; done
kv=$(basename packages/lib/modules/*)
depmod -b "$PWD/packages" "$kv"
mkdir -p ram/{bin,dev,etc,lib/modules,mnt/repo,mnt/output,proc,sys,tmp,run,root}
chmod 700 ram/root
install packages/bin/busybox ram/bin/
install /out/sovrel ram/bin/
install /src/init ram/init
install /src/drill ram/bin/rescue-drill
install /src/rescue-files ram/bin/rescue-files
for mod in virtio_pci virtio_rng virtio_blk sd_mod uas usb_storage xhci_pci ehci_pci ahci nvme hid_generic usbhid i8042 atkbd ext4 vfat nls_cp437 nls_ascii nls_utf8 exfat loop; do
    modprobe -d "$PWD/packages" -S "$kv" --show-depends "$mod"
done | awk '$1=="insmod" && !seen[$2]++ {print $2}' > files
while read -r src; do
    cp "$src" ram/lib/modules/
    basename "$src" >> ram/etc/modules
done <files
(cd ram; find . -print0 | cpio --null -o -H newc | gzip -1) >initrd.gz
grub-mkstandalone -d "$PWD/packages/usr/lib/grub/x86_64-efi" -O x86_64-efi --locales="" --fonts="" -o BOOTX64.EFI "boot/grub/grub.cfg=/src/grub.cfg" "vmlinuz=$(echo packages/boot/vmlinuz-*)" "initrd.gz=initrd.gz"
truncate -s 160M media.img
printf 'label: gpt\nstart=2048, size=323584, type=U\n' | sfdisk media.img
mkfs.fat -F32 -n SOVREL --offset=2048 media.img 161792
mmd -i media.img@@1M ::EFI ::EFI/BOOT
mcopy -i media.img@@1M BOOTX64.EFI ::EFI/BOOT/
cp media.img /out/sovrel-rescue.img
cd /out
sha256sum sovrel-rescue.img >sovrel-rescue.img.sha256

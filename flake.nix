{
  # Prospect — reproducible dev environment + hardware-free e2e lab tooling.
  #
  #   nix develop            # enter the dev shell
  #   hack/e2e/up.sh 3       # virtual "rack": 3 UEFI VMs + sushy Redfish BMC
  #   hack/e2e/smoke.sh      # verify the lab end-to-end
  #   hack/e2e/down.sh       # tear it all down
  description = "Prospect dev environment and hardware-free e2e lab";

  # Pinned to the exact rev the host already has cached (same as the user's
  # `nixpkgs` registry pin) so the first `nix develop` doesn't re-download the
  # world. Bump freely — nothing here depends on this specific rev.
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/0f7663154ff2fec150f9dbf5f81ec2785dc1e0db";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAll (pkgs: rec {
        # sushy-tools (OpenStack's Redfish BMC emulator) is not packaged in
        # nixpkgs, so we build it from the PyPI sdist. Pure nix, no venv.
        # Runtime deps per its requirements.txt: pbr, Flask, requests,
        # tenacity, bcrypt, WebOb — plus the libvirt python binding for the
        # libvirt backend we use in hack/e2e.
        sushy-tools = pkgs.python3Packages.buildPythonApplication rec {
          pname = "sushy-tools";
          version = "2.2.0";
          pyproject = true;
          src = pkgs.fetchPypi {
            pname = "sushy_tools";
            inherit version;
            hash = "sha256-tWLvjyoI4Up9fR3V0iEByzZlIHbOiXi9B3TKGjaOrag=";
          };
          build-system = with pkgs.python3Packages; [ pbr setuptools ];
          dependencies = with pkgs.python3Packages; [
            flask
            requests
            tenacity
            bcrypt
            webob
            libvirt # python binding, matches pkgs.libvirt
          ];
          # Upstream tests need stestr/oslotest; not worth the closure here.
          doCheck = false;
        };
        default = sushy-tools;
      });

      devShells = forAll (pkgs: {
        default = pkgs.mkShell {
          packages = [
            # --- Go toolchain (go.mod says `go 1.26`) ---
            pkgs.go_1_26
            pkgs.gopls
            pkgs.golangci-lint
            pkgs.sqlc
            pkgs.oapi-codegen

            # --- local Postgres for store dev/tests (hack/dev/postgres.sh) ---
            pkgs.postgresql_16

            # --- lab OIDC IdP for the auth path (hack/dev/dex.sh) ---
            # dex is an OIDC provider (Apache-2.0); prospectd is a pure relying
            # party against it. Two static lab users + a public PKCE client.
            pkgs.dex-oidc

            # --- e2e lab: virtualization ---
            pkgs.qemu_kvm # qemu-system-<host-arch> + qemu-img (host arch only, smaller closure)
            pkgs.libvirt # virsh + session daemons (virtqemud/libvirtd auto-spawn on qemu:///session)

            # --- e2e lab: Redfish BMC emulator + helpers ---
            self.packages.${pkgs.system}.sushy-tools
            # python3 with bcrypt: hack/e2e uses it to generate the htpasswd
            # for sushy basic auth and as a throwaway HTTP server for ISOs.
            (pkgs.python3.withPackages (ps: [ ps.bcrypt ]))
            pkgs.xorriso
            pkgs.zstd
            pkgs.curl
            pkgs.jq

            # --- inspection ramdisk ISO build (ramdisk/build-iso.sh) ---
            # grub-mkrescue (+ mtools for the EFI FAT image) assembles the
            # UEFI-bootable ISO; the EFI build (x86_64-efi platform) is
            # required — the lab's OVMF guests boot UEFI only, and the
            # BIOS-only grub2 produces an ISO OVMF cannot boot. xz decompresses
            # the kernel's .ko.xz modules into the initramfs (the stock kernel
            # builds virtio/AHCI as modules, so the ramdisk must carry them).
            pkgs.grub2_efi
            pkgs.mtools
            pkgs.xz
          ];

          # UEFI firmware for the lab VMs. hack/e2e reads these; explicit
          # pflash paths beat libvirt firmware auto-discovery on nix.
          env = {
            PROSPECT_OVMF_CODE = "${pkgs.OVMF.fd}/FV/OVMF_CODE.fd";
            PROSPECT_OVMF_VARS = "${pkgs.OVMF.fd}/FV/OVMF_VARS.fd";
            # Rootless everything: the lab runs against the per-user libvirt.
            LIBVIRT_DEFAULT_URI = "qemu:///session";
            # Inspection ramdisk kernel + its module tree, consumed by
            # ramdisk/build-iso.sh. The stock nixpkgs kernel ships virtio/AHCI
            # as loadable modules; the builder stages the ones the guest needs.
            PROSPECT_KERNEL = "${pkgs.linux}/bzImage";
            PROSPECT_KERNEL_MODULES = "${pkgs.linux.modules}";
          };
        };
      });
    };
}

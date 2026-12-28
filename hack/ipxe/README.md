# Custom iPXE binary

This builds `snponly.efi` for UEFI x86 machines that hang in the embedded `snp.efi`.

```bash
docker build --output type=local,dest=_out hack/ipxe
```

Run the provider with `--ipxe-snponly-path` pointing at `_out/snponly.efi`, and `--ipxe-snponly-macs` listing the machines to serve it to.
When the provider runs in a container, mount the file into it.

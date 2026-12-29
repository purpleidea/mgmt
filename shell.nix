let
  nixpkgs = fetchTarball "https://github.com/NixOS/nixpkgs/tarball/nixos-26.11";
  pkgs = import nixpkgs { config = {}; overlays = []; };
in

pkgs.mkShellNoCC {
  packages = with pkgs; [
    # Pin to go 1.26.x until discussion #1018 is resolved.
    # https://github.com/purpleidea/mgmt/discussions/1018
    #go
    go_1_26

    # goyacc and goimports
    gotools

    ragel
    nex
  ];
}


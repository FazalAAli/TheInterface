{
  description = "Go backend + React Router frontend monorepo, wired via ConnectRPC";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.05";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs =
    { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (
      system:
      let
        pkgs = import nixpkgs { inherit system; };
      in
      {
        devShells.default = pkgs.mkShell {
          packages = [
            # scaffold:region:devshell-packages:start
            pkgs.go_1_25
            pkgs.buf
            pkgs.bun
            pkgs.just
            pkgs.air
            pkgs.sqlc
            pkgs.goose
            pkgs.sqlite
            # scaffold:region:devshell-packages:end
            # speech: whisper.cpp via cgo (pkg-config), Silero VAD via onnxruntime (dlopen'd)
            pkgs.pkg-config
            pkgs.whisper-cpp
            pkgs.onnxruntime
          ];
          CGO_ENABLED = "1";
          ONNXRUNTIME_LIB = "${pkgs.onnxruntime}/lib/libonnxruntime.so";
          shellHook = ''
            echo "Dev shell ready. Run 'just' to see available tasks."
          '';
        };
      }
    );
}

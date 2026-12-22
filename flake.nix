{
  description = "yggdrasil - shared metadata cache for ratatosk (TMDB, TheTVDB, TheXEM)";

  inputs.nixpkgs.url = "github:nixos/nixpkgs/nixos-26.11";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      version = "sha-" + (self.shortRev or self.dirtyShortRev or "dev");
    in
    {
      packages = forAllSystems (pkgs: {
        default = pkgs.buildGoModule {
          pname = "yggdrasil";
          inherit version;
          src = self;
          vendorHash = "sha256-h49chNxOMzKUKN26Hf51eZjtfu7zIY0PRhI5w8XhDrQ=";
          subPackages = [ "cmd/yggdrasil" ];
          env.CGO_ENABLED = "0";
          ldflags = [
            "-s"
            "-w"
            "-X main.version=${version}"
          ];
          meta = {
            description = "Shared metadata cache for ratatosk";
            license = nixpkgs.lib.licenses.gpl3Only;
            mainProgram = "yggdrasil";
          };
        };
      });

      # services.yggdrasil is taken (the mesh network)
      nixosModules.default =
        {
          config,
          lib,
          pkgs,
          ...
        }:
        let
          cfg = config.services.yggdrasil-metadata;
        in
        {
          options.services.yggdrasil-metadata = {
            enable = lib.mkEnableOption "yggdrasil";
            package = lib.mkOption {
              type = lib.types.package;
              default = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
              description = "The yggdrasil package.";
            };
            address = lib.mkOption {
              type = lib.types.str;
              default = "127.0.0.1:8080";
              description = "Address to listen on (YGGDRASIL_ADDR).";
            };
            environmentFile = lib.mkOption {
              type = lib.types.path;
              description = "File with the API keys, as KEY=value lines.";
            };
          };

          config = lib.mkIf cfg.enable {
            systemd.services.yggdrasil-metadata = {
              description = "yggdrasil metadata cache";
              wantedBy = [ "multi-user.target" ];
              after = [ "network-online.target" ];
              wants = [ "network-online.target" ];
              environment = {
                YGGDRASIL_ADDR = cfg.address;
                YGGDRASIL_DATA = "/var/lib/yggdrasil-metadata";
              };
              serviceConfig = {
                ExecStart = lib.getExe cfg.package;
                EnvironmentFile = cfg.environmentFile;
                Restart = "on-failure";
                DynamicUser = true;
                StateDirectory = "yggdrasil-metadata";
                StateDirectoryMode = "0700";
                CapabilityBoundingSet = "";
                LockPersonality = true;
                MemoryDenyWriteExecute = true;
                NoNewPrivileges = true;
                PrivateDevices = true;
                PrivateTmp = true;
                ProtectClock = true;
                ProtectControlGroups = true;
                ProtectHome = true;
                ProtectHostname = true;
                ProtectKernelLogs = true;
                ProtectKernelModules = true;
                ProtectKernelTunables = true;
                ProtectProc = "invisible";
                ProtectSystem = "strict";
                RestrictAddressFamilies = [
                  "AF_INET"
                  "AF_INET6"
                ];
                RestrictNamespaces = true;
                RestrictRealtime = true;
                SystemCallArchitectures = "native";
                SystemCallFilter = [
                  "@system-service"
                  "~@privileged"
                ];
                UMask = "0077";
              };
            };
          };
        };
    };
}

# yggdrasil

Metadata for [ratatosk](https://github.com/ratatosk-labs/ratatosk): TMDB, TheTVDB and
TheXEM, served with one set of keys and one shared cache, so ratatosk instances
do not each need keys or ask the services for the same answers.

Two things in one module:

- `metadata`: the Go package ratatosk uses, either talking to the services
  directly or, through `metadata.NewRemote`, to a yggdrasil server.
- `cmd/yggdrasil`: the server, built into a container image by ko.

## Running

| Variable | |
|---|---|
| `YGGDRASIL_ADDR` | listen address, default `:8080` |
| `YGGDRASIL_DATA` | cache directory, default `/data` |
| `YGGDRASIL_TMDB_API_KEY` | TMDB key (required) |
| `YGGDRASIL_TVDB_API_KEY` | TheTVDB key (none: TheTVDB off) |
| `YGGDRASIL_TVDB_PIN` | TheTVDB subscriber PIN, when the key needs one |

No keys are built into the binary.

Cached answers are dropped after six months (TMDB's terms). Images are not
served: posters link to the providers' CDNs.

Answers carry `Cache-Control`, so a CDN in front can keep lookups for 6 hours
and searches for an hour; status, health and errors are never kept.

### NixOS

The flake has the package and a module:

```nix
inputs.yggdrasil.url = "github:ratatosk-labs/yggdrasil";
# in the host's modules:
imports = [ inputs.yggdrasil.nixosModules.default ];
services.yggdrasil-metadata = { # services.yggdrasil is the mesh network
  enable = true; # listens on 127.0.0.1:8080
  environmentFile = "/var/lib/secrets/yggdrasil.env"; # the keys, outside the store
};
```

When `go.mod` changes, update `vendorHash` in `flake.nix` (`nix build` prints the new one).

## API

All `GET`, JSON. 404: not found; 503: no key for that service; 502: the service failed. `/v1/` answers only clients whose User-Agent starts with `ratatosk/` (403 otherwise); `/healthz` and `/health` are open.

- `/v1/status` (`?check=1` also tries the keys and TheXEM, at most every 5 minutes, or every minute while one fails)
- `/health` for monitoring: `{"status","tmdb","tvdb","xem","cache"}`, each `ok`, `off` (TheTVDB without a key) or the error; 503 when any part fails. `/healthz` is the liveness probe and never asks upstream.
- `/v1/tmdb/series?q=`, `/v1/tmdb/series/{id}?group=`, `/v1/tmdb/series/{id}/groups`, `/v1/tmdb/tvdb/{tvdbId}`
- `/v1/tmdb/movies?q=`, `/v1/tmdb/movies/{id}`
- `/v1/tvdb/series?q=`, `/v1/tvdb/series/{id}`
- `/v1/xem/names`, `/v1/xem/shows`, `/v1/xem/{tvdbId}/mappings`, `/v1/xem/{tvdbId}/numbers`

## Attribution

This product uses TMDB and the TMDB APIs but is not endorsed, certified, or
otherwise approved by TMDB. Series metadata from TheTVDB. Scene numbering from TheXEM.

Licensed GPL-3.0.

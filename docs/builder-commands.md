# Builder command policy

The builder manager checks the effective command before it fetches source.
A nonempty Package `spec.buildcmd` takes precedence over Environment `spec.builder.command`.
The builder checks each HTTP request independently.
Use the exact spelling in the first column.

| Command | Execution in an updated builder |
| --- | --- |
| Empty or `/build` | `/build` |
| `build` or `/usr/local/bin/build` | `/usr/local/bin/build` |
| `./build.sh` | The executable script in the source directory |
| `sh build.sh` | `/bin/sh ./build.sh` in the source directory |
| Approved absolute path | The configured wrapper without arguments |

## Upgrade

Check existing Package and Environment commands before you update the manager.
Move custom build steps and arguments into an executable wrapper in the builder image.
Use a clean absolute path without whitespace or shell operators, for example `/opt/acme/build`.
Set `FISSION_BUILDER_COMMAND` in the builder image and `spec.builder.command` in the Environment to that path.
Omit the Package override or set it to the same path.
For local builds, use the same image and pass the exact path to `--buildcmd`.
The CLI checks the wrapper against the image configuration and starts the image by ID.
Setting the variable on the host does not approve a wrapper.

Update the builder binary in each environment image.
The new manager restricts requests it sends to older images.
Older images still apply their original command rules to direct requests and use their original executable search path.

## Trust boundary

Restrict write access to Environments and builder images.
Only use shared builders for trusted source.
Scripts and package managers can run source code with the permissions of the builder.
The builder removes Fission signing keys from the child environment.
This does not isolate the child from other files, processes or network services.
Use prebuilt deployment packages for untrusted source.

# Optional TailConnect workers

The [signaling worker](signal-worker) and [statistics worker](stats-worker) are licensed under the [GNU Affero General Public License, version 3 only](LICENSE) (`AGPL-3.0-only`). The signaling server embedded in the desktop application and the shared protocol remain under the [core GPLv3 license](../LICENSE).

If you modify a worker and run it for remote users, prominently offer those users the corresponding source of the running version, free of charge, as described in [AGPLv3 section 13](https://spdx.org/licenses/AGPL-3.0-only.html). Put a source link where users interact with the service. Test that they can retrieve it.

Include the modified worker, license, build and deployment inputs, and the shared types it needs. The statistics worker uses [protocol types](../packages/protocol). Use example configuration in place of live credentials. Exclude production data and private keys.

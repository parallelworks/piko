package serverapi

// UserHeader names the platform user a request reached the daemon for. The platform sets it on every request it forwards, so a request carrying it is remote.
const UserHeader = "X-PW-User"

// ViaAgentHeader is set to "1" by a trusted bridge only after authorizing login through a pw agent.
const ViaAgentHeader = "X-PW-Via-Agent"

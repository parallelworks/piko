package serverapi

// UserHeader names the platform user a request reached the daemon for. The platform sets it on every request it forwards, so a request carrying it is remote.
const UserHeader = "X-PW-User"

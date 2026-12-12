// Package identity provides neutral runtime identity values, a pure development
// constructor and the canonical deployment validator. It does not read process
// state or environment or generate random IDs. Services supply their fixed name
// and retain responsibility for loading and startup validation.
package identity

// Package authorization evaluates server-side permission policies for trusted
// principals. Callers must build principals only from server-resolved identity
// and policy data; request fields, device preferences, and role labels are not
// proof of identity or owner authority.
package authorization

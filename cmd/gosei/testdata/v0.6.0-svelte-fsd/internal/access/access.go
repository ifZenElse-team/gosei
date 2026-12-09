// Package access names the roles of the application: the words its
// modules declare access in, web.Role(access.Admin), and check with
// auth.RequireRole(ctx, access.Admin).
//
// It is not a module — it has no Name, and every module may import it —
// and it holds role names only: no types, no functions, nothing a module
// owns. Behaviour modules share goes through the contract of the module
// that owns it.
//
// Admin is the role of AUTH__ADMIN_ROLE, the one that administers the
// users of the accounts.
package access

// Admin administers the application.
const Admin = "admin"

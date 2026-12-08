// Package errs defines structured API errors modeled on Google AIP-193.
//
// Each [Error] has a [Code], a message for people, and typed details. Every
// error made by [New] or a constructor includes an [ErrorInfo] whose reason
// defaults to the code name.
//
// # Creating errors
//
// Start with a constructor, then add context:
//
//	err := errs.AlreadyExists("Username is taken.").
//		Reason("USERNAME_TAKEN").
//		Wrap(cause)
//
// Builder methods modify the error they are called on, so create a new error
// each time instead of sharing a package-level variable. Invalid reasons and
// metadata keys are ignored.
//
// # Checking errors
//
// Use [IsCode] to check the category of an error. Use [errors.Is] to match
// both code and reason.
//
// # Client safety
//
// [DebugInfo] and wrapped causes are meant for logs. Code that writes
// responses must not send them to clients.
package errs
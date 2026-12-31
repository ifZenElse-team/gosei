package web

import (
	"regexp"
	"strings"

	"github.com/danielgtaylor/huma/v2/validation"
)

// This file is the wording of the field errors of failed tags. Huma says
// what a JSON Schema expects ("expected length >= 10"); a field error is
// shown to a person under the field it is about ("must be at least 10
// characters long"). The API and the pages get the same text, from the hook
// every error of Huma goes through (huma.NewError in problem.go).

// wording is what to say in place of a message of Huma: format is Huma's,
// say gets what stands for its verbs.
type wording struct {
	format string
	say    func(args []string) string
}

func says(text string) func([]string) string {
	return func([]string) string { return text }
}

func with(prefix, suffix string) func([]string) string {
	return func(args []string) string { return prefix + args[0] + suffix }
}

// counted is with for a number of things: "at least 1 item", "3 items".
func counted(prefix, one, many string) func([]string) string {
	return func(args []string) string {
		if args[0] == "1" {
			return prefix + "1 " + one
		}
		return prefix + args[0] + " " + many
	}
}

const (
	wholeNumber = "must be a whole number"
	aNumber     = "must be a number"
	aBoolean    = "must be true or false"
	anEmail     = "must be an e-mail address"
	aDateTime   = "must be a date and time, like 2026-12-31T10:30:00Z"
	isRequired  = "is required"
)

// wordings are tried in order: the general format, "expected string to be
// %s" of a patternDescription, comes after those it would match too.
var wordings = []wording{
	{validation.MsgExpectedRequiredProperty, says(isRequired)},
	{validation.MsgExpectedDependentRequiredProperty, func(args []string) string { return "is required when " + args[1] + " is given" }},
	{"required %s parameter is missing", says(isRequired)},
	{"File required", says(isRequired)},
	{"At least one file is required", says(isRequired)},
	{"Multiple files received but only one was expected", says("must be one file")},
	{"Invalid mime type: got %v, expected %v", func(args []string) string { return wrongMediaType(args[0], strings.Split(args[1], ",")) }},
	{validation.MsgExpectedMinLength, func(args []string) string {
		if args[0] == "1" {
			return "must not be empty"
		}
		return "must be at least " + args[0] + " characters long"
	}},
	{validation.MsgExpectedMaxLength, func(args []string) string {
		return counted("must be at most ", "character", "characters")(args) + " long"
	}},
	{validation.MsgExpectedMinimumNumber, with("must be at least ", "")},
	{validation.MsgExpectedMaximumNumber, with("must be at most ", "")},
	{validation.MsgExpectedExclusiveMinimumNumber, with("must be more than ", "")},
	{validation.MsgExpectedExclusiveMaximumNumber, with("must be less than ", "")},
	{validation.MsgExpectedNumberBeMultipleOf, with("must be a multiple of ", "")},
	{validation.MsgExpectedMinItems, counted("must have at least ", "item", "items")},
	{validation.MsgExpectedMaxItems, counted("must have at most ", "item", "items")},
	{validation.MsgExpectedArrayItemsUnique, says("must not have an item twice")},
	{validation.MsgExpectedOneOf, with("must be one of ", "")},
	{validation.MsgExpectedConst, with("must be ", "")},
	{validation.MsgExpectedMatchPattern, with("must match the pattern ", "")},
	{validation.MsgExpectedRFC3339DateTime, says(aDateTime)},
	{"invalid date/time for format %s", says(aDateTime)},
	{validation.MsgExpectedRFC3339Date, says("must be a date, like 2026-12-31")},
	{validation.MsgExpectedRFC3339Time, says("must be a time, like 10:30:00Z")},
	{validation.MsgExpectedRFC5322Email, says(anEmail)},
	{validation.MsgExpectedRFC5322EmailBare, says(anEmail)},
	{validation.MsgExpectedRFC5890Hostname, says("must be a host name")},
	{validation.MsgExpectedRFC2673IPv4, says("must be an IPv4 address")},
	{validation.MsgExpectedRFC2373IPv6, says("must be an IPv6 address")},
	{validation.MsgExpectedRFCIPAddr, says("must be an IP address")},
	{validation.MsgExpectedRFC3986URI, says("must be a URL")},
	{validation.MsgExpectedRFC3986AbsoluteURI, says("must be a full URL, like https://example.com")},
	{validation.MsgExpectedRFC4122UUID, says("must be a UUID")},
	{validation.MsgExpectedBoolean, says(aBoolean)},
	{"invalid boolean", says(aBoolean)},
	{validation.MsgExpectedInteger, says(wholeNumber)},
	{"invalid integer", says(wholeNumber)},
	{validation.MsgExpectedNumber, says(aNumber)},
	{"invalid float", says(aNumber)},
	{"invalid floating value", says(aNumber)},
	{validation.MsgExpectedString, says("must be a text")},
	{validation.MsgExpectedArray, says("must be a list")},
	{validation.MsgExpectedObject, says("must be an object")},
	{validation.MsgExpectedBase64String, says("must be base64")},
	{validation.MsgExpectedBePattern, with("must be ", "")},
}

// humanMessage is what the field error of a message of Huma says; a
// message it does not know — a resolver's of the application — is left as
// it is.
func humanMessage(msg string) string {
	for _, w := range wordings {
		if args, ok := verbs(w.format, msg); ok {
			return w.say(args)
		}
	}
	return msg
}

var verb = regexp.MustCompile(`%[dsv]`)

// verbs are what stands in msg for the verbs of format, and whether msg
// has its form.
func verbs(format, msg string) ([]string, bool) {
	parts := verb.Split(format, -1)
	rest, ok := strings.CutPrefix(msg, parts[0])
	if !ok {
		return nil, false
	}
	if len(parts) == 1 {
		return nil, rest == ""
	}
	var args []string
	for _, between := range parts[1 : len(parts)-1] {
		arg, after, ok := strings.Cut(rest, between)
		if !ok {
			return nil, false
		}
		args, rest = append(args, arg), after
	}
	last, ok := strings.CutSuffix(rest, parts[len(parts)-1])
	return append(args, last), ok
}

// wrongMediaType is the message of a file whose declared media type is not
// among those the part accepts.
func wrongMediaType(got string, accepted []string) string {
	for i := range accepted {
		accepted[i] = strings.TrimSpace(accepted[i])
	}
	list := accepted[len(accepted)-1]
	if len(accepted) > 1 {
		list = strings.Join(accepted[:len(accepted)-1], ", ") + " or " + list
	}
	return "must be a file of the type " + list + ", not " + got
}

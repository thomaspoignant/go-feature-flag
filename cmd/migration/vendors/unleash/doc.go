// Package unleash lets the official Unleash SDKs use this service, alone or as a cache in front of an Unleash server.
//
// A flag of the flag file is written this way:
//   - each activation strategy is a targeting rule, whose kind is the name of the strategy. Its condition holds the
//     segments, the constraints and what the strategy itself checks (rollout, list of users, addresses...);
//   - the variations are "disabled", "enabled" (without a variant) and one per variant;
//   - the variants of a strategy are the split of its rule. The variants of the flag itself (deprecated by Unleash)
//     are repeated in each rule without variants of its own, with "from: flag" in the extra fields of the split. When a
//     rule gives "enabled" beside them, the SDKs receive them in the strategies that use them.
//
// An edit of the flag file gives the same answers here and in the SDKs, or is refused when the file is loaded.
// What was already wrong in Unleash (unknown segment or operator, invalid value, unknown type of payload, segment
// number above 32 bits) is kept by the import, and sent unchanged, with "notSupported" and the reason in the extra
// fields of the condition, of the bucket or of the segment. What the import accepts is never refused later.
//
// The official SDKs do not agree on everything. The Go SDK is followed, except where it is alone against both the
// Node.js SDK and Yggdrasil (the core shared by the Ruby, Python, Java, .NET and PHP SDKs, and by Unleash Edge):
//
//   - an inverted NUM_*, DATE_* or SEMVER_* constraint when the user has no valid value: the Go SDK answers false,
//     the others true. We answer true;
//   - numbers are compared with 64 bits floats, and Infinity is one; the Go SDK does not read Infinity, and is more
//     precise;
//   - a currentTime with a space or a lower case t or z, or +0200, is valid; in Go it is not, but "00:00:00,5Z" is;
//   - spaces around the address of a user are not removed: it is in no range; the Go SDK removes them;
//   - İ and Σ, when the case is ignored, become the same lower case letters as in JavaScript and Rust;
//   - an empty entry in a list ("a,,b", or a trailing comma) does not match a user without value; it does in Go;
//   - REGEX, SEMVER_GTE, SEMVER_LTE and IN_CIDR are unknown to the Go SDK 5.1.0, which skips the strategy;
//   - a dependency on some variants of a parent also checks the variants set on the flag itself; Go only checks the
//     ones of the strategies;
//   - a flexibleRollout strategy without stickiness uses "default" (Go panics), and strategy variants without groupId
//     work (Go: the flag is off);
//   - strategy variants without stickiness use the one of the strategy (Go: "default");
//   - spaces around the names in the list of hosts are ignored;
//   - an IPv4 address written as an IPv6 one (::ffff:10.0.0.1) is not in the IPv4 ranges, nor equal to 10.0.0.1; it is
//     in Go. Servers that listen on IPv4 and IPv6 together often see such addresses. The Unleash server passes them to
//     its evaluator (Node.js) as they are, and so does Unleash Edge, so the frontend API does it too when the address
//     comes from X-Forwarded-For or from the browser.
//
// Differences that remain with SDKs other than Go, on documents that the Unleash interface does not produce:
//
//   - an unknown segment turns the flag off when its strategy is reached. In Node.js only the strategy is skipped, and
//     in Yggdrasil the flag is always off;
//   - a constraint having no value (STR_*, IN_CIDR), or a value or a salt with a quote or a backslash, can turn the
//     flag off in Yggdrasil;
//   - an unknown operator or an invalid constraint value skips the strategy; in Yggdrasil the flag is always off;
//   - a date constraint on another field than currentTime: Node.js always uses the current time, Go when the user has
//     no value, Yggdrasil never. The answer here is the one of two of them;
//   - without userId and sessionId, variants stick to remoteAddress as in Go and Node.js; Yggdrasil draws at random;
//   - the variants of a strategy use their own stickiness; Yggdrasil uses the one of the strategy, which is the same in
//     every document made by Unleash;
//   - the Node.js SDK hashes texts with characters outside of ASCII (a userId with an accent) in a way of its own, so
//     such a user can already be in another bucket there than in every other SDK;
//   - a dependency on some variants, when the parent is on without any variant, is met in Go and Yggdrasil, not in
//     Node.js;
//   - a flexibleRollout strategy without groupId uses an empty one, as in Go and Node.js; Yggdrasil uses the name of
//     the flag;
//   - Node.js reads some values in its own way: spaces around the values of a constraint are removed, but not the ones
//     of a list of users or addresses; IN [""] matches nobody; an empty text is the number 0; "0x0c", " 12", a date
//     without a time and the version " 1.2.3" are valid; an inverted constraint whose own value is invalid is true.
//     The answer here is again the one of two SDKs: NOT (NUM_LT 12) is false for a user whose value is an empty text,
//     as in Node.js and Go, and true in Yggdrasil. The only values of users that are not read as in Node.js are the
//     dates in the words of a language or in an order of their own ("May 6, 2031", "05/06/2031", "1"): here they are
//     not valid;
//   - rare values on which this service follows none of them: a version whose pre-release number has 20 digits or
//     more, with SEMVER_LTE or SEMVER_GTE, and the currentTime "0";
//   - Yggdrasil also reads "infinity" and "INF" as numbers, "2031-05-06T00:00:00 Z" and a second 60 as dates;
//   - IN_CIDR: Node.js accepts a user whose address is a range, or has a zone (10.1.2.3/8, fe80::1%eth0); Yggdrasil
//     ignores a range with spaces around it. \w, \d, \s and \b in REGEX also know the letters outside of ASCII there;
//   - ranges of IPv6 addresses in the remoteAddress strategy are ignored by Node.js. It also accepts a text that is
//     not an address, when the user has the same one. For Yggdrasil only, the range ::/0 of this strategy has
//     ::ffff:10.0.0.1;
//   - an empty text is a missing value here, in Go and in Node.js; for Yggdrasil it is a value like another one, for
//     example to draw a share of the users or a variant;
//   - variants that all have a weight of 0 give the flag without a variant; Yggdrasil fails, and the flag is off;
//   - percentages that are not integers are accepted, as in Go and Node.js; Yggdrasil turns the strategy off.
//
// The frontend API follows the one of the Unleash server 7: the currentTime sent by a browser is ignored, a missing
// remoteAddress is the one of the connection, and a missing sessionId is drawn at each request. An IPv4 connection
// always has an IPv4 address here, as with Unleash and Edge when they listen on IPv4 only; when they listen on IPv6
// too, they see ::ffff:10.0.0.1, which no IPv4 range contains.
//
// The "tag" filter of /api/client/features is ignored, as the documents do not have the tags: the SDK gets more flags.
// The answers of /api/client/delta and /api/client/streaming always hold all the flags.
//
// All of this only concerns the answers given by this service, to browser and mobile SDKs. Server SDKs evaluate the
// flags themselves, and receive the same strategies as from Unleash.
package unleash

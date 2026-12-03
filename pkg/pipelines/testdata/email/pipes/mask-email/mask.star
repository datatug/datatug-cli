# SPDX-License-Identifier: Apache-2.0
# mask-email: masks the local part of an email address (reference fixture,
# contract baseline section 10). All lengths are in Unicode code points.

def _invalid(item):
    """Returns the rejection reason, or None when the item is a valid address."""
    if type(item) != "string":
        return "not a string"
    if item.count("@") != 1:
        return "expected exactly one @"
    local, _, domain = item.rpartition("@")
    if local == "":
        return "empty local part"
    if domain == "":
        return "empty domain"
    for c in item.codepoints():
        if c.isspace():
            return "contains whitespace"
    return None

def process(item, params):
    character = params["character"]
    if len(list(character.codepoints())) != 1:
        fail("parameter character must be exactly one Unicode code point")

    reason = _invalid(item)
    if reason != None:
        # Record-level errors are data. If `rejected` is not connected this
        # emit fails the run (E_RUNTIME): invalid items are never dropped.
        emit("rejected", {"value": item, "reason": reason})
        return None

    local, _, domain = item.rpartition("@")
    cps = list(local.codepoints())
    n = len(cps)
    first = params["preserveFirst"]
    last = params["preserveLast"]
    if n > first + last:
        masked = "".join(cps[:first]) + character * (n - first - last) + "".join(cps[n - last:])
    else:
        # Short local part: never reveal it entirely.
        masked = character * n
    emit("email", masked + "@" + domain)
    return None

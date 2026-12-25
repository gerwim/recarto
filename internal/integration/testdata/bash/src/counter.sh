#!/usr/bin/env bash
set -eu

twice() { ## def function twice
    printf '%d\n' "$(($1 * 2))"
}

function total { ## def function total
    local result
    result=$(twice "$1") ## ref twice; call total -> twice
    printf '%s\n' "$result"
}

total 3 ## ref total

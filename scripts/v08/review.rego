package v08

default allow := false
allow if {
    input.actor == "owner"
    input.repo == "alpha"
    input.action == "review"
    input.doc == "source"
    input.version == "1"
    input.revoked == false
}

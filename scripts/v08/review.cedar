permit(principal == User::"owner", action == Action::"review", resource == Repo::"alpha")
when { context.doc == "source" && context.version == "1" && !context.revoked };

# Acknowledge webhook delivery by status alone

Executors can accept responsibility for an action before an external effect is observable. Treat only HTTP 200 and 201 as delivery acknowledgment without requiring a response body. Show an acknowledged revision as delivered. Only an authenticated `succeeded` result marks it as executed. Retry all other outcomes up to the configured attempt limit, using one stable key per action and revision because a lost response can conceal a completed effect.

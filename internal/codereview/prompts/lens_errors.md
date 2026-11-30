# Lens: error handling (id: `error-handling`)

Errors handled wrongly in the changed code: errors ignored or swallowed, errors logged but execution continues in a broken state, wrong error returned or wrapped, error checked on the wrong variable, exceptions/rejections that escape where they will crash or be lost, cleanup (close, unlock, rollback, cancel) skipped on an error path, silent fallbacks that hide failures and return plausible-but-wrong data, retries that cannot succeed or never stop.

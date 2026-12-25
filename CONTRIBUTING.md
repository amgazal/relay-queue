# Contributing

Bug reports and small fixes are welcome. For a larger change, open an issue first so we can agree on the approach.

You need Go 1.27, Node 22, Python 3.10 and Docker.

```sh
make test-schema
export RELAY_TEST_DATABASE_URL=postgres://relay:relay_local@127.0.0.1:5432/relay
make test-integration    # Go tests with the race detector
make test-clients        # JavaScript and Python workers against a real API
make smoke               # the whole stack in containers
```

- A change to how jobs move between states needs a test that runs it from several workers at once.
- Add a migration as a new numbered file. Never edit one that has been released.
- A new route or field goes in `docs/openapi.json` too.
- Say in the pull request what you ran.

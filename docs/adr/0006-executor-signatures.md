# Pin the executor signature profile and public keys

AwaitOK defaults to ML-DSA-44 for post-quantum webhook authentication and supports an explicit Ed25519 profile for existing receivers. The optional hybrid profile requires both independent signatures so stripping either signature cannot weaken verification. Operators distribute public keys out of band and pin the expected profile at the executor, accepting manual rotation to keep trust independent of the incoming request and online discovery.

package persist

/// Persist provides a way to persist data structures to disk.
///
/// It is extremely high performance, but achieving that performance comes with
/// tradeoffs.
///
/// Design doc: go/cache-memdump-dd
///
/// Advantages over other file formats:
/// * Zero-copy decoding and encoding
///   * File formats such as capnproto / flatbuffers are zero-copy decoding
/// * Extremely good encoding parallelism.
/// * Smaller file size than any other wire format out there.
///   * This is achieved via a complete lack of indirection
///   * Because it's a zero-copy format though, compression may not be a good
///      idea.
/// * Higher performance than any other wire format out there
///   * Again, this is achieved via a complete lack of indirection
///
/// Disadvantages over other file formats:
/// * Heavy use of unsafe pointers. A user could theoretically point at an
///   arbitrary place in memory.
///   * A user could simply write custom types that act like Flatbuffer's
///     offset if they choose to do so though.
/// * Requires data to be mmap'd at a specific address.
/// * Doesn't support schema evolution natively in the file format.
///
/// When to use:
/// This is primarily designed for the use case of a cache.
/// A cache is uniquely suited to this use case, because:
/// * Schema evolution doesn't matter - you just ignore old schemas.
/// * In the extremely unlikely event that the address you need is unavailable,
///   you just ignore the cache entry.
/// * You can just cache the go data structures directly - no need to convert
///   to an intermediate format.

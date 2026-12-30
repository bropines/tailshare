import org.tailshare.sdk.TailShare

fun main(args: Array<String>) {
    val profile = args.single().replace("\\","\\\\").replace("\"","\\\"")
    val engine = TailShare("""{"profile":"$profile"}""")
    engine.use {
        check(it.call("""{"op":"status"}""").contains("\"pin\""))
    }
    check(runCatching { engine.call("""{"op":"status"}""") }.exceptionOrNull() is IllegalStateException)
    println("Kotlin embedded PASS")
}

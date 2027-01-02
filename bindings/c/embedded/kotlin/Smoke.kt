import org.tailshare.sdk.TailShare

fun main(args: Array<String>) {
    val profile = args.single().replace("\\","\\\\").replace("\"","\\\"")
    val engine = TailShare("""{"profile":"$profile"}""")
    engine.use {
        check(it.capabilities().contains("\"features\":2"))
        check(it.resourceUpdate("eco").contains("\"ok\""))
        check(it.driveCatalogWithTimeout("missing", 0, -1).contains("invalid"))
        check(it.syncStatus().contains("\"rejected\""))
        check(it.sendText("absent", "\"🌏\n\\").contains("\"untrusted\""))
        check(it.call("""{"op":"status"}""").contains("\"pin\""))
    }
    check(runCatching { engine.call("""{"op":"status"}""") }.exceptionOrNull() is IllegalStateException)
    println("Kotlin embedded PASS")
}

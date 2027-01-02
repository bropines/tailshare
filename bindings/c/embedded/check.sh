#!/bin/sh
# Linux smoke checks. Keep generated binaries and host identities out of the source tree.
set -eu
cd "$(dirname "$0")"
work=$(mktemp -d)
trap 'rm -r "$work"' EXIT
export LD_LIBRARY_PATH="$work${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
python3 generate.py --check
go test -race -count=1 .
go build -buildmode=c-shared -o "$work/libtailshare_engine.so" .
cc -std=c11 -Wall -Wextra -Werror example/check.c -L"$work" -ltailshare_engine -o "$work/check"
"$work/check" "$(python3 -c 'import json,sys; print(json.dumps({"profile":sys.argv[1]}))' "$work/c")"
c++ -std=c++17 -Wall -Wextra -Werror cpp/check.cpp -L"$work" -ltailshare_engine -o "$work/check-cpp"
"$work/check-cpp" "$(python3 -c 'import json,sys; print(json.dumps({"profile":sys.argv[1]}))' "$work/cpp")"
python3 -B python/loopback.py "$work/libtailshare_engine.so"
python3 -B python/sync_test.py "$work/libtailshare_engine.so"

for extra in "$@"; do
    case "$extra" in
        --typescript)
            sh typescript/check.sh "$work"
            ;;
        --rust)
            RUSTFLAGS="${RUSTFLAGS:-} -Lnative=$work" CARGO_TARGET_DIR="$work/target" \
                cargo test --locked --manifest-path rust/Cargo.toml
            ;;
        --dotnet)
            cp -R dotnet "$work/dotnet"
            dotnet run --project "$work/dotnet/Loopback"
            ;;
        --swift)
            swiftc -I swift/CShim -L "$work" swift/TailShare.swift swift/main.swift -o "$work/swift-check"
            "$work/swift-check" "$work/swift-profile"
            ;;
        --kotlin)
            : "${JAVA_HOME:?Set JAVA_HOME to the JDK root}"
            cc -std=c11 -Wall -Wextra -Werror -fPIC -shared \
                -I"$JAVA_HOME/include" -I"$JAVA_HOME/include/linux" kotlin/tailshare_jni.c \
                -L"$work" -ltailshare_engine -o "$work/libtailshare_jni.so"
            if [ -n "${KOTLIN_COMPILER_LIB:-}" ]; then
                std=$(echo "$KOTLIN_COMPILER_LIB"/kotlin-stdlib-[0-9]*.jar)
                "$JAVA_HOME/bin/java" -cp "$KOTLIN_COMPILER_LIB/*" org.jetbrains.kotlin.cli.jvm.K2JVMCompiler \
                    -no-stdlib -no-reflect -cp "$std" -d "$work/check.jar" kotlin/*.kt
                "$JAVA_HOME/bin/java" -Djava.library.path="$work" -cp "$work/check.jar:$std" SmokeKt "$work/kotlin-profile"
            else
                kotlinc kotlin/TailShare.kt kotlin/Smoke.kt -include-runtime -d "$work/check.jar"
                "$JAVA_HOME/bin/java" -Djava.library.path="$work" -jar "$work/check.jar" "$work/kotlin-profile"
            fi
            ;;
        *) echo "Unknown test: $extra" >&2; exit 2 ;;
    esac
done

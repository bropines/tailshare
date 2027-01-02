#include "tailshare.hpp"
#include <cassert>
#include <iostream>

int main(int argc, char **argv) {
    assert(argc == 2);
    tailshare::Engine e(argv[1]);
    assert(e.status().find("\"pin\"") != std::string::npos);
    assert(e.capabilities().find("\"features\":2") != std::string::npos);
    assert(e.resource_update("eco") == R"({"code":"ok"})");
    assert(e.send_text("missing", "\"\n\\🌏").find("untrusted") != std::string::npos);
    assert(e.drive_catalog("missing", 0).find("rejected") != std::string::npos);
    assert(e.sync_status().find("rejected") != std::string::npos);
    assert(e.drive_catalog_with_timeout("missing", 0, 86400001).find("invalid") != std::string::npos);
    e.close();
    try {
        e.status();
        return 1;
    } catch (const tailshare::AbiError& err) {
        assert(err.code == TS_ENGINE_CLOSED);
    }
    std::cout << "C++ embedded PASS\n";
}

package com.github.kr328.clash.design.model

import java.util.concurrent.ConcurrentHashMap

class ProxyPageState {
    var bottom = false
    var urlTesting = false
    val testingProxies: MutableSet<String> = ConcurrentHashMap.newKeySet()
}

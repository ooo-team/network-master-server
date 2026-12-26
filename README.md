# Сетевые компоненты Zveronics

[WsSignalingServer](WsSignalingServer/README.md) сообщает участникам состав комнаты, пересылает предложения WebRTC и согласует канал для каждой пары клиентов. Если за пять секунд не удалось подтвердить WebRTC и оба клиента поддерживают резервную связь, игровые данные идут через WebSocket сервера. Состояние матча и обработка ходов остаются у клиентов.

| Где искать | Назначение | Как проверить |
| --- | --- | --- |
| [main.go](WsSignalingServer/main.go), [server.go](WsSignalingServer/server.go) | Запуск Go, HTTP, WebSocket, управление комнатами | Запрос `/health` и подключения из двух вкладок |
| [peer.go](WsSignalingServer/peer.go), [room.go](WsSignalingServer/room.go), [types.go](WsSignalingServer/types.go) | Соединения, членство, порядок входа, формат сообщений | Сопоставить `all_peers` у двух участников, затем `peer_left` |
| [test.html](WsSignalingServer/test.html) | Ручная проверка обмена сигнальными сообщениями на localhost | Переслать тестовое сообщение из A в B |
| [TestSignServUnity](TestSignServUnity/README.md) | Самостоятельный Unity-стенд со своим WebRTC-кодом | Дождаться открытия канала и обменяться текстом |
| Соседний проект `Zveronics/Assets/Plugins/P2PNet` | Транспорт самой игры | См. `Zveronics/Docs/multiplayer-test.md` в общей рабочей папке |

[plans.md](plans.md) описывает первоначальный замысел. В текущем Go-модуле нет отдельного STUN/TURN-сервиса, регистрации игроков и `/api/login`. Basic Auth относится к администрированию комнат. Данные комнат находятся в памяти одного процесса. После перезапуска прежний список участников не восстанавливается.

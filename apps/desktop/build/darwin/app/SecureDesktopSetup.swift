import Foundation
import ServiceManagement

enum SecureDesktopSetup {
    static func configure(_ action: String, completion: @escaping (Bool, String?) -> Void) {
        let service = SMAppService.daemon(plistName: "dev.itsarvind.tailassist.unlock.plist")
        let failure: (Error) -> Void = { error in
            let detail = error as NSError
            completion(false, "\(detail.localizedDescription) (\(detail.domain):\(detail.code))")
        }
        switch action {
        case "register":
            do { try service.register(); completion(true, nil) }
            catch {
                // A daemon registration can return EPERM while successfully
                // recording a pending OS approval. Keep that reviewable state.
                if service.status == .requiresApproval { completion(true, nil) }
                else { failure(error) }
            }
        case "unregister":
            if service.status == .notRegistered || service.status == .notFound {
                completion(true, nil)
                return
            }
            Task { @MainActor in
                do { try await service.unregister(); completion(true, nil) } catch { failure(error) }
            }
        case "open_settings":
            SMAppService.openSystemSettingsLoginItems()
            completion(true, nil)
        default:
            completion(false, "Unsupported native setup action")
        }
    }
}

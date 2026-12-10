// Native display helper. Retains virtual displays until deletion or stdin EOF.
// CGVirtualDisplay is an optional private OS API: availability is probed at
// runtime and failures are reported explicitly instead of creating fake outputs.
#import <Foundation/Foundation.h>
#import <CoreGraphics/CoreGraphics.h>

@interface TAVirtualDescriptor : NSObject
@property(nonatomic,copy) NSString *name;
@property(nonatomic) unsigned int maxPixelsWide;
@property(nonatomic) unsigned int maxPixelsHigh;
@property(nonatomic) CGSize sizeInMillimeters;
@property(nonatomic) CGPoint whitePoint;
@property(nonatomic) CGPoint redPrimary;
@property(nonatomic) CGPoint greenPrimary;
@property(nonatomic) CGPoint bluePrimary;
@property(nonatomic) unsigned int vendorID;
@property(nonatomic) unsigned int productID;
@property(nonatomic) unsigned int serialNum;
@property(nonatomic,strong) dispatch_queue_t queue;
@end
@interface TAVirtualMode : NSObject
- (instancetype)initWithWidth:(unsigned int)width height:(unsigned int)height refreshRate:(double)rate;
@end
@interface TAVirtualSettings : NSObject
@property(nonatomic) unsigned int hiDPI;
@property(nonatomic,copy) NSArray *modes;
@end
@interface TAVirtualDisplay : NSObject
- (instancetype)initWithDescriptor:(id)descriptor;
- (BOOL)applySettings:(id)settings;
@property(nonatomic,readonly) unsigned int displayID;
@end

static NSMutableDictionary<NSString *,id> *owned;
static NSDictionary *ModeInfo(CGDisplayModeRef mode) {
 double scale=(double)CGDisplayModeGetPixelWidth(mode)/MAX(1,CGDisplayModeGetWidth(mode));
 double hz=CGDisplayModeGetRefreshRate(mode);if(hz==0)hz=60;
 return @{ @"width":@(CGDisplayModeGetWidth(mode)),@"height":@(CGDisplayModeGetHeight(mode)),@"scale":@(scale),@"refresh_hz":@(hz) };
}
static NSDictionary *DisplayInfo(CGDirectDisplayID display) {
 NSString *key=[NSString stringWithFormat:@"%u",display];
 CGDisplayModeRef current=CGDisplayCopyDisplayMode(display);
 NSMutableArray *modes=[NSMutableArray array];
 CFArrayRef all=CGDisplayCopyAllDisplayModes(display,(__bridge CFDictionaryRef)@{(__bridge NSString *)kCGDisplayShowDuplicateLowResolutionModes:@YES});
 if(all){for(CFIndex i=0;i<CFArrayGetCount(all);i++){
  NSDictionary *info=ModeInfo((CGDisplayModeRef)CFArrayGetValueAtIndex(all,i));
  if(![modes containsObject:info])[modes addObject:info];
 }CFRelease(all);}
 NSDictionary *result=@{@"id":key,@"name":[NSString stringWithFormat:@"%@ %u",owned[key]?@"TailAssist virtual display":@"Display",display],@"virtual":@((BOOL)(owned[key]!=nil)),@"current":current?ModeInfo(current):@{},@"modes":modes};
 if(current)CGDisplayModeRelease(current);return result;
}
static NSArray *Displays(void){
 uint32_t count=0;CGError err=CGGetOnlineDisplayList(0,NULL,&count);if(err!=kCGErrorSuccess)return @[];
 CGDirectDisplayID *ids=calloc(MAX(1,count),sizeof(CGDirectDisplayID));
 err=CGGetOnlineDisplayList(count,ids,&count);NSMutableArray *results=[NSMutableArray array];
 if(err==kCGErrorSuccess){for(uint32_t i=0;i<count;i++){[results addObject:DisplayInfo(ids[i])];}}
 free(ids);return results;
}
static BOOL Available(void){return NSClassFromString(@"CGVirtualDisplayDescriptor")&&NSClassFromString(@"CGVirtualDisplay")&&NSClassFromString(@"CGVirtualDisplayMode")&&NSClassFromString(@"CGVirtualDisplaySettings");}
static NSString *HandleDisplayRequest(NSDictionary *request,id *data) {
 NSString *action=request[@"action"];NSString *key=request[@"id"];
 if([action isEqual:@"status"]){
  *data=@{@"backend":@"coregraphics",@"can_create":@(Available()),@"can_set_mode":@YES,@"hint":Available()?@"Virtual displays last while TailAssist is running. macOS private display APIs may vary between OS versions.":@"Virtual display APIs are unavailable on this macOS version.",@"displays":Displays()};return nil;
 }
 if([action isEqual:@"remove"]){if(!owned[key])return @"Only virtual displays created by this TailAssist process can be removed.";[owned removeObjectForKey:key];*data=@{};return nil;}
 NSDictionary *mode=request[@"mode"];
 NSUInteger w=[mode[@"width"] unsignedIntegerValue],h=[mode[@"height"] unsignedIntegerValue],scale=[mode[@"scale"] unsignedIntegerValue];double hz=[mode[@"refresh_hz"] doubleValue];
 if(w<320||h<200||w>8192||h>8192||(scale!=1&&scale!=2)||!isfinite(hz)||hz<24||hz>240||w*h*scale*scale>8192*8192)return @"Invalid display mode.";
 if([action isEqual:@"create"]){
  if(!Available())return @"Virtual display APIs are unavailable on this macOS version.";
  if(owned.count>=4)return @"At most four TailAssist virtual displays may be active.";
  TAVirtualDescriptor *desc=(id)[[NSClassFromString(@"CGVirtualDisplayDescriptor") alloc] init];
  desc.name=@"TailAssist Virtual Display";desc.maxPixelsWide=(unsigned int)(w*scale);desc.maxPixelsHigh=(unsigned int)(h*scale);
  desc.sizeInMillimeters=CGSizeMake(w*25.4/110.0,h*25.4/110.0);
  desc.whitePoint=CGPointMake(0.3127,0.3290);desc.redPrimary=CGPointMake(0.64,0.33);desc.greenPrimary=CGPointMake(0.30,0.60);desc.bluePrimary=CGPointMake(0.15,0.06);
  desc.vendorID=0x5441;desc.productID=1;desc.serialNum=arc4random_uniform(UINT32_MAX-1)+1;
  desc.queue=dispatch_get_global_queue(QOS_CLASS_USER_INITIATED,0);
  TAVirtualDisplay *display=(id)[[NSClassFromString(@"CGVirtualDisplay") alloc] initWithDescriptor:desc];
  if(!display)return @"macOS refused to create a virtual display. Check the active console session.";
  TAVirtualMode *nativeMode=(id)[[NSClassFromString(@"CGVirtualDisplayMode") alloc] initWithWidth:(unsigned int)(w*scale) height:(unsigned int)(h*scale) refreshRate:hz];
  TAVirtualSettings *settings=(id)[[NSClassFromString(@"CGVirtualDisplaySettings") alloc] init];settings.hiDPI=scale==2;settings.modes=@[nativeMode];
  if(![display applySettings:settings])return @"macOS refused the virtual display settings.";
  NSString *newKey=[NSString stringWithFormat:@"%u",display.displayID];owned[newKey]=display;
  // Let WindowServer publish the display before querying its current mode.
  for(int attempt=0;attempt<20;attempt++){
   CFRunLoopRunInMode(kCFRunLoopDefaultMode,0.1,false);
   CGDisplayModeRef active=CGDisplayCopyDisplayMode(display.displayID);if(active){CGDisplayModeRelease(active);break;}
  }
  CGDisplayModeRef active=CGDisplayCopyDisplayMode(display.displayID);
  if(!active){[owned removeObjectForKey:newKey];return @"WindowServer did not activate the virtual display.";}
  CGDisplayModeRelease(active);
  *data=DisplayInfo(display.displayID);return nil;
 }
 if([action isEqual:@"mode"]){
  NSScanner *scanner=[NSScanner scannerWithString:key?:@""];unsigned long long raw=0;
  if(![scanner scanUnsignedLongLong:&raw]||!scanner.isAtEnd||raw>UINT32_MAX)return @"Invalid display ID.";
  CGDirectDisplayID display=(CGDirectDisplayID)raw;
  CFArrayRef all=CGDisplayCopyAllDisplayModes(display,(__bridge CFDictionaryRef)@{(__bridge NSString *)kCGDisplayShowDuplicateLowResolutionModes:@YES});
  if(!all)return @"Display was not found.";
  CGDisplayModeRef match=NULL;
  for(CFIndex i=0;i<CFArrayGetCount(all);i++){
   CGDisplayModeRef candidate=(CGDisplayModeRef)CFArrayGetValueAtIndex(all,i);NSDictionary *info=ModeInfo(candidate);
   if([info[@"width"] unsignedIntegerValue]==w&&[info[@"height"] unsignedIntegerValue]==h&&fabs([info[@"scale"] doubleValue]-scale)<0.01&&fabs([info[@"refresh_hz"] doubleValue]-hz)<0.1){match=candidate;break;}
  }
  if(!match){CFRelease(all);return @"Requested mode is not advertised by this display.";}
  CGError err=CGDisplaySetDisplayMode(display,match,NULL);CFRelease(all);
  if(err!=kCGErrorSuccess)return [NSString stringWithFormat:@"macOS rejected display mode (%d).",err];
  *data=@{};return nil;
 }
 return @"Unknown display action.";
}
int main(void){@autoreleasepool {
 owned=[NSMutableDictionary dictionary];char *line=NULL;size_t capacity=0;
 while(getline(&line,&capacity,stdin)>=0){@autoreleasepool {
  NSData *input=[[NSString stringWithUTF8String:line] dataUsingEncoding:NSUTF8StringEncoding];
  id request=[NSJSONSerialization JSONObjectWithData:input options:0 error:nil];id data=@{};NSString *error;
  @try {error=[request isKindOfClass:[NSDictionary class]]?HandleDisplayRequest(request,&data):@"Invalid request.";}
  @catch(NSException *exception){error=[NSString stringWithFormat:@"Native display API failed: %@",exception.reason];}
  NSDictionary *reply=error?@{@"error":error}:@{@"data":data?:@{}};
  NSData *json=[NSJSONSerialization dataWithJSONObject:reply options:0 error:nil];fwrite(json.bytes,1,json.length,stdout);fputc('\n',stdout);fflush(stdout);
 }}
 free(line);[owned removeAllObjects];return 0;
}}
